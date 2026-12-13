//go:build windows

// SPDX-License-Identifier: GPL-2.0-or-later

package usb

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"
)

// diskHelper is the elevated part of giving a USB device's disk to a VM, one
// process per disk, started through UAC by its session and ended with it. It
// finds the disk below the device and checks it may be given (chooseDisk), makes
// Windows let go of it (diskHold), and serves the whole disk over NBD on a socket
// file in its own folder, which only the person who started the session may
// connect to. It ends when the client (QEMU) goes, the session process goes, or
// the disk goes, and gives the disk back to Windows. Its orders are its command
// line alone; the socket's path it makes itself. What it changed that outlives it
// (a disk taken offline) is in its journal, which the next helper or a repair
// undoes.
type diskHelper struct {
	device    string
	parentPID int
	readOnly  bool
	log       func(string)

	journalPath string
	journal     helperJournal
}

// RunDiskHelper serves the disk of one device until its session ends. It returns
// the process exit code.
func RunDiskHelper(device string, parentPID int, readOnly bool, log func(string)) int {
	if !isElevated() {
		return ExitNotAdministrator
	}
	if err := ensureHelperDir(); err != nil {
		log(err.Error())
		return ExitRefused
	}
	h := &diskHelper{
		device:      device,
		parentPID:   parentPID,
		readOnly:    readOnly,
		log:         log,
		journalPath: journalPath(device),
	}
	return h.run()
}

func (h *diskHelper) status(state, message string) {
	h.log(state + ": " + message)
	writeHelperStatus(h.device, state, message)
}

func (h *diskHelper) save() { _ = writeJournal(h.journalPath, h.journal) }

// run serves the disk and answers the process exit code. The code is named so
// that the deferred hand-back decides it: the journal is still there while
// serve returns, so the hand-back, not this function, knows whether Windows got
// the disk again.
func (h *diskHelper) run() (code int) {
	parentStart, ok := processStart(h.parentPID)
	if !ok {
		h.log("the disk session has gone already")
		return ExitUsage
	}
	recoverStale(h.log)
	if _, exists := readJournal(h.journalPath); exists {
		h.status(helperFailed, "Another session has this device.")
		return ExitRefused
	}
	h.status(helperPreparing, "Checking the disk.")
	if !strings.HasPrefix(strings.ToUpper(h.device), `USB\VID_`) ||
		strings.Contains(strings.ToUpper(h.device), "&MI_") || !devtreePresent(h.device) {
		h.status(helperFailed, "The device is not a USB device that is plugged in.")
		return ExitRefused
	}
	var listed *Device
	for _, d := range List() {
		if equalFold(d.InstanceID, h.device) {
			device := d
			listed = &device
			break
		}
	}
	if listed == nil {
		h.status(helperFailed, "Windows does not list the device.")
		return ExitRefused
	}
	if code := listed.DiskRefusalCode(); code != "" {
		h.status(helperFailed, "The device cannot be given as a disk: "+code)
		return ExitRefused
	}
	choice := chooseDisk(h.device, readInventory())
	if !choice.OK() {
		h.status(helperFailed, choice.Message)
		switch choice.Reason {
		case ReasonNoMedium:
			return ExitNoMedium
		case ReasonSeveralDisks:
			return ExitSeveralDisks
		case ReasonSystemDisk:
			return ExitSystemDisk
		}
		return ExitRefused
	}
	disk := *choice.Disk
	h.log(fmt.Sprintf("disk %d: %s %s, %d MiB, %d-byte sectors, %s, %d volume(s)%s",
		disk.Number, disk.Vendor, disk.Product, disk.Size>>20, disk.SectorSize,
		map[bool]string{true: "removable media", false: "fixed"}[disk.RemovableMedia],
		len(choice.Volumes), map[bool]string{true: ", read-only", false: ""}[h.readOnly]))

	h.journal = helperJournal{
		Device:       h.device,
		DiskInstance: disk.Instance,
		HelperPID:    os.Getpid(),
		Started:      time.Now().UTC(),
	}
	h.save()
	code = -1
	defer func() {
		// Whatever ended the serving, the disk is Windows' again before the
		// journal goes. A refusal keeps its own message in the status, for the
		// session to show why.
		if recoverDisk(h.journal, h.log) {
			_ = os.Remove(h.journalPath)
			if code == ExitOK || code == ExitGone {
				h.status(helperDone, "Windows has the disk again.")
			}
			return
		}
		// The disk is still not Windows'. Keep the journal so that a repair can
		// finish the hand-back, and say so instead of reporting the serving's own
		// reason: the session shows a disk that needs repair, not a clean end.
		h.save()
		code = ExitNotRestored
	}()
	code = h.serve(disk, choice.Volumes, parentStart)
	return code
}

func (h *diskHelper) serve(disk diskEntry, vols []volumeEntry, parentStart time.Time) int {
	// A fixed disk is also taken offline, so that Windows mounts nothing the
	// guest makes on it; media that can be taken out (sticks, cards) cannot be,
	// and are held by their volume locks alone.
	hold, err := takeDisk(disk.Number, vols, !disk.RemovableMedia, h.log, func() {
		number := disk.Number
		h.journal.OfflineDisk = &number
		h.save()
	})
	if err != nil {
		if errors.Is(err, errDiskInUse) {
			h.status(helperFailed, err.Error())
			return ExitDiskInUse
		}
		var gone *diskGoneError
		if errors.As(err, &gone) {
			h.status(helperFailed, err.Error())
			return ExitGone
		}
		h.status(helperFailed, err.Error())
		return ExitRefused
	}
	defer hold.release()
	if !hold.tookOffline && h.journal.OfflineDisk != nil {
		h.journal.OfflineDisk = nil
		h.save()
	}

	store, err := openPhysicalDisk(disk.Number, h.readOnly)
	if err != nil {
		h.status(helperFailed, err.Error())
		return ExitRefused
	}
	defer store.Close()

	socket := helperSocketPath(h.device)
	removeSocket(socket)
	listener, err := net.Listen("unix", socket)
	if err != nil {
		h.status(helperFailed, "The disk's socket could not be made: "+err.Error())
		return ExitRefused
	}
	defer func() {
		_ = listener.Close()
		removeSocket(socket)
	}()
	if err := allowParentOnly(socket, h.parentPID); err != nil {
		h.log("the socket's permissions were not set: " + err.Error())
	}

	server := newNBDServer(store, func(m string) { h.log("nbd: " + m) })
	served := make(chan nbdEnd, 1)
	go func() {
		end, _ := server.serve(listener)
		served <- end
	}()
	h.status(helperReady, fmt.Sprintf("Serving the disk (%d MiB, %d-byte sectors).", store.Length()>>20, store.SectorSize()))

	why := ""
	for {
		select {
		case end := <-served:
			h.log("serving ended: " + end.String())
			if end == nbdDiskGone || store.Gone() {
				return ExitGone
			}
			return ExitOK
		case <-time.After(500 * time.Millisecond):
		}
		if !processAlive(h.parentPID, parentStart) {
			why = "the disk session has ended"
		} else if !devtreePresent(h.device) {
			why = "the device was unplugged"
		}
		if why != "" {
			break
		}
	}
	h.log("serving ended: " + why)
	_ = listener.Close()
	select {
	case end := <-served:
		if end == nbdDiskGone || store.Gone() {
			return ExitGone
		}
	case <-time.After(30 * time.Second):
	}
	if why == "the device was unplugged" {
		return ExitGone
	}
	return ExitOK
}

// recoverDisk puts back what a disk session's journal names: a disk it took
// offline is brought online, found by its device instance (its number may have
// changed). A disk that is not present needs nothing: offline was not persistent.
// It answers whether nothing is left to undo.
func recoverDisk(j helperJournal, log func(string)) bool {
	if j.OfflineDisk == nil {
		return true
	}
	var found *diskEntry
	for _, d := range readInventory().Disks {
		if equalFold(d.Instance, j.DiskInstance) {
			disk := d
			found = &disk
			break
		}
	}
	if found == nil {
		log("the disk taken offline is not present; it will be online when it comes back")
		j.OfflineDisk = nil
		return true
	}
	if diskIsOffline(found.Number) {
		if err := onlineDisk(found.Number, log); err != nil {
			log("the disk could not be brought online: " + err.Error())
			return false
		}
	}
	rescanDisk(found.Number, log)
	j.OfflineDisk = nil
	return true
}

// removeSocket removes a socket file of this helper's naming in its folder, which
// a helper that was stopped left.
func removeSocket(path string) {
	if filepath.Dir(path) != helperDir() || !strings.HasSuffix(strings.ToLower(path), ".sock") {
		return
	}
	_ = os.Remove(path)
}

// allowParentOnly lets the person who started the session read and write the
// socket (connecting needs writing), besides SYSTEM and Administrators; everyone
// else, who may read the folder, cannot connect. Set by SID: a socket file cannot
// be opened.
func allowParentOnly(socket string, parentPID int) error {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(parentPID))
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	var token windows.Token
	if err := windows.OpenProcessToken(h, windows.TOKEN_QUERY, &token); err != nil {
		return err
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil {
		return err
	}
	sid := user.User.Sid.String()
	code, out := runTool(filepath.Join(system32(), "icacls.exe"), socket,
		"/inheritance:r",
		"/grant:r", "*S-1-5-18:F",
		"/grant:r", "*S-1-5-32-544:F",
		"/grant:r", "*"+sid+":RW")
	if code != 0 {
		return fmt.Errorf("usb: granting the socket: %s", maskText(out))
	}
	return nil
}
