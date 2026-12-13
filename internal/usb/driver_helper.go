//go:build windows

// SPDX-License-Identifier: GPL-2.0-or-later

package usb

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows/registry"
)

// Exit codes of the elevated helpers: what the session tells the person.
const (
	ExitOK               = 0
	ExitUsage            = 2
	ExitNotAdministrator = 3
	ExitRefused          = 10
	ExitForeignDriver    = 11
	ExitBadDriver        = 12
	ExitDiskInUse        = 20
	ExitNoMedium         = 21
	ExitSeveralDisks     = 22
	ExitSystemDisk       = 23
	ExitGone             = 24
	ExitNotRestored      = 30
)

// driverHelper is the elevated part of giving a USB device to a VM, one process
// per device, started through UAC by its session and ended with it. It makes
// libusb-win32's driver (libusb0.sys) an upper filter of the device, so that
// every request the session sends goes straight to the device, and keeps
// Windows' own functions of the device (a disk, an iPhone's photo and usbmux
// interfaces) disabled so that nothing in Windows talks to it meanwhile. When the
// session ends, crashed or not, it puts everything back. Its orders are its
// command line alone, which the person approved; it reads nothing from the guest
// and nothing a person could have written.
type driverHelper struct {
	device    string
	parentPID int
	log       func(string)

	journalPath string
	journal     helperJournal
	replug      bool
	// preparedArrival is when the device last arrived as the preparation ended: a
	// later arrival is the replug the person was asked for.
	preparedArrival int64
	// waiting are children that would be disabled only at the device's next
	// start, and the arrival they were tried in.
	waiting        map[string]bool
	waitingArrival int64
}

// RunDriverHelper prepares the device, holds it while its session lives, and
// puts back what it changed. It returns the process exit code.
func RunDriverHelper(device string, parentPID int, log func(string)) int {
	if !isElevated() {
		return ExitNotAdministrator
	}
	if err := ensureHelperDir(); err != nil {
		log(err.Error())
		return ExitRefused
	}
	h := &driverHelper{
		device:      device,
		parentPID:   parentPID,
		log:         log,
		journalPath: journalPath(device),
		waiting:     map[string]bool{},
	}
	return h.run()
}

func (h *driverHelper) status(state, message string) {
	h.log(state + ": " + message)
	writeHelperStatus(h.device, state, message)
}

func (h *driverHelper) save() { _ = writeJournal(h.journalPath, h.journal) }

func (h *driverHelper) run() int {
	parentStart, ok := processStart(h.parentPID)
	if !ok {
		h.log("the session has gone already")
		return ExitUsage
	}
	recoverStale(h.log)
	if _, exists := readJournal(h.journalPath); exists {
		// A session for this device that is still alive has its helper; a second
		// one would undo its changes.
		h.status(helperFailed, "Another session has this device.")
		return ExitRefused
	}
	if code := h.prepare(); code != ExitOK {
		h.restore()
		removeServiceIfUnused(h.log)
		return code
	}
	h.hold(parentStart)
	if !h.restore() {
		return ExitNotRestored
	}
	return ExitOK
}

func (h *driverHelper) prepare() int {
	h.status(helperPreparing, "Preparing the device.")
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
	if code := listed.RefusalCode(); code != "" {
		h.status(helperFailed, "The device cannot be given: "+code)
		return ExitRefused
	}
	upper, err := devtreeFilters(h.device, true)
	if err != nil {
		h.status(helperFailed, err.Error())
		return ExitRefused
	}
	for _, f := range upper {
		if equalFold(f, driverServiceName) {
			h.status(helperFailed, "libusb0 is already a filter of this device; it is not this helper's to change.")
			return ExitForeignDriver
		}
	}
	if code, ok := h.serviceReady(); !ok {
		return code
	}

	lower, _ := devtreeFilters(h.device, false)
	h.journal = helperJournal{
		Device:        h.device,
		UpperOriginal: upper,
		LowerOriginal: lower,
		HelperPID:     os.Getpid(),
		Started:       time.Now().UTC(),
	}
	h.save()
	h.log(fmt.Sprintf("device: %s (%s, %s); upper '%s', lower '%s'",
		devtreeDescription(h.device), devtreeService(h.device), devtreeStatus(h.device),
		strings.Join(upper, ","), strings.Join(lower, ",")))
	if code := h.disableChildren(); code != ExitOK {
		return code
	}

	h.journal.FiltersSet = true
	h.save()
	if err := devtreeSetFilters(h.device, true, append(append([]string{}, upper...), driverServiceName)); err != nil {
		h.status(helperFailed, err.Error())
		return ExitRefused
	}
	// Apple's lower filter takes part in its devices' mode switches; upstream's
	// draft PR 201 takes it out too.
	var lowerKept []string
	for _, f := range lower {
		if !equalFold(f, "AppleLowerFilter") {
			lowerKept = append(lowerKept, f)
		}
	}
	if err := devtreeSetFilters(h.device, false, lowerKept); err != nil {
		h.status(helperFailed, err.Error())
		return ExitRefused
	}
	if code := h.pnpUtil("/restart-device", h.device); code == 3010 {
		h.replug = true
	} else {
		h.waitStarted()
	}
	if code := h.disableChildren(); code != ExitOK {
		return code
	}
	h.preparedArrival = devtreeArrival(h.device)
	if h.replug {
		h.status(helperReplug, "Windows could not restart the device while something used it. Unplug it and plug it in again.")
	} else {
		h.status(helperReady, "The device is ready.")
	}
	return ExitOK
}

// disableChildren disables the device's children that are not disabled yet. A
// disk Windows will not let go of (pnputil asks for a restart: a file is open on
// it) stops the session; any other child only needs the device plugged in again.
func (h *driverHelper) disableChildren() int {
	// A child Windows would disable only at its next start is not asked again
	// until the device arrives again (pnputil answers "pending restart"
	// meanwhile, every time).
	arrival := devtreeArrival(h.device)
	if arrival != h.waitingArrival {
		h.waiting = map[string]bool{}
		h.waitingArrival = arrival
	}
	for _, child := range devtreeChildren(h.device) {
		if devtreeDisabled(child) || h.waiting[child] {
			continue
		}
		if !containsFold(h.journal.Children, child) {
			h.journal.Children = append(h.journal.Children, child)
			h.save()
		}
		code := h.pnpUtil("/disable-device", child)
		if devtreeDisabled(child) {
			h.log("disabled: " + devtreeDescription(child))
			continue
		}
		if equalFold(devtreeClass(child), "DiskDrive") {
			h.status(helperFailed, "Windows is using a disk on this device. Close what uses it or eject it in Windows first.")
			return ExitDiskInUse
		}
		h.log(fmt.Sprintf("still running (%d): %s", code, devtreeDescription(child)))
		h.waiting[child] = true
		h.replug = true
	}
	return ExitOK
}

// hold keeps the device while the session lives, disabling the children Windows
// makes again when the device re-enumerates.
func (h *driverHelper) hold(parentStart time.Time) {
	present := devtreePresent(h.device)
	for processAlive(h.parentPID, parentStart) {
		now := devtreePresent(h.device)
		if now != present {
			if now {
				h.log("the device is back")
			} else {
				h.log("the device left")
			}
			present = now
		}
		if now {
			h.disableChildren()
			if h.replug && devtreeStarted(h.device) && devtreeArrival(h.device) != h.preparedArrival {
				h.replug = false
				h.status(helperReady, "The device is ready.")
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	h.log("the session has ended")
}

func (h *driverHelper) restore() bool {
	return restoreJournal(h.journalPath, h.log, func(state string) {
		if state == helperDone {
			writeHelperStatus(h.device, helperDone, "Windows has the device again.")
			return
		}
		writeHelperStatus(h.device, helperRestoring, "Putting Windows' drivers back.")
	})
}

// restoreJournal puts back what the journal names. It answers whether nothing is
// left to undo.
func restoreJournal(path string, log func(string), status func(string)) bool {
	j, ok := readJournal(path)
	if !ok {
		if _, err := os.Stat(path); err == nil {
			log("unreadable journal kept: " + path)
			return false
		}
		return true
	}
	if status != nil {
		status(helperRestoring)
	}
	ok = true
	// A disk session's journal: the disk it took offline.
	if j.OfflineDisk != nil {
		ok = recoverDisk(j, log)
		_ = writeJournal(path, j)
	}
	if j.FiltersSet {
		if err := devtreeSetFilters(j.Device, true, j.UpperOriginal); err != nil {
			ok = false
			log("filters not put back: " + err.Error())
		} else if err := devtreeSetFilters(j.Device, false, j.LowerOriginal); err != nil {
			ok = false
			log("filters not put back: " + err.Error())
		} else {
			j.FiltersSet = false
			_ = writeJournal(path, j)
			log("filters put back")
			if devtreePresent(j.Device) {
				runTool(filepath.Join(system32(), "pnputil.exe"), "/restart-device", j.Device)
				for i := 0; i < 40 && !devtreeStarted(j.Device); i++ {
					time.Sleep(250 * time.Millisecond)
				}
			}
		}
	}
	var left []string
	for _, child := range j.Children {
		if devtreePresent(child) {
			runTool(filepath.Join(system32(), "pnputil.exe"), "/enable-device", child)
			if devtreeDisabled(child) {
				left = append(left, child)
			}
			continue
		}
		// A child that is not present (the device is unplugged, or in the mode
		// macOS switched it to) loses its disabled mark, so that it starts enabled
		// when it appears again: nothing waits for a replug or a repair.
		if devtreeMarkedDisabled(child) {
			if devtreeClearDisabledMark(child) {
				log("absent, disabled mark taken off: " + devtreeDescription(child))
			} else {
				left = append(left, child)
			}
		}
	}
	j.Children = left
	_ = writeJournal(path, j)
	if len(left) > 0 {
		log(fmt.Sprintf("%d function(s) of the device are still disabled", len(left)))
		ok = false
	}
	if ok {
		_ = os.Remove(path)
		if status != nil {
			status(helperDone)
		}
	}
	removeServiceIfUnused(log)
	return ok
}

// recoverStale undoes what sessions whose helper has gone left behind, before
// this one changes anything (device sessions and disk sessions alike).
func recoverStale(log func(string)) {
	for _, path := range journals() {
		j, ok := readJournal(path)
		if ok && j.HelperPID != os.Getpid() && isHelperProcess(j.HelperPID) {
			continue
		}
		log("recovering what an earlier session left: " + filepath.Base(path))
		restoreJournal(path, log, nil)
	}
}

// Repair undoes every session whose helper has gone: what the window's repair
// does. It returns the exit code the command line reports.
func Repair(log func(string)) int {
	if !isElevated() {
		return ExitNotAdministrator
	}
	if err := ensureHelperDir(); err != nil {
		log(err.Error())
		return ExitRefused
	}
	ok := true
	for _, path := range journals() {
		j, read := readJournal(path)
		if read && j.HelperPID != 0 && isHelperProcess(j.HelperPID) {
			continue
		}
		if !restoreJournal(path, log, nil) {
			ok = false
		}
	}
	removeServiceIfUnused(log)
	if !ok {
		return ExitNotRestored
	}
	return ExitOK
}

// ---- the driver's service ----

// serviceReady makes this helper's copy of the driver the service's image. The
// service is this helper's when its ImagePath is our copy; one of another
// libusb-win32 installation is left alone, and the session refused. The bundled
// file must match the pinned hash: the program folder is the person's own and
// anyone could have put another file there.
func (h *driverHelper) serviceReady() (int, bool) {
	ours := false
	exists := false
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Services\`+driverServiceName, registry.QUERY_VALUE)
	if err == nil {
		exists = true
		image, _, err := key.GetStringValue("ImagePath")
		ours = err == nil && equalFold(image, driverImagePath)
		key.Close()
	}
	if exists && !ours {
		h.status(helperFailed, "Another installation of libusb-win32 is on this PC; this helper does not change it.")
		return ExitForeignDriver, false
	}
	systemCopy := filepath.Join(system32(), "drivers", driverFileName)
	if !fileExists(systemCopy) || sha256File(systemCopy) != driverSHA256 {
		// The bytes that are checked are the bytes that are written.
		if !bundledDriverUsable() {
			h.status(helperFailed, "The bundled driver file is missing or not the expected one. Reinstall Reims-Go.")
			return ExitBadDriver, false
		}
		if err := os.WriteFile(systemCopy, bundledDriver, 0o644); err != nil {
			h.status(helperFailed, "The driver file could not be written: "+err.Error())
			return ExitBadDriver, false
		}
	}
	if ours {
		return ExitOK, true
	}
	code, out := runTool(filepath.Join(system32(), "sc.exe"), "create", driverServiceName,
		"type=", "kernel", "start=", "demand", "binPath=", driverImagePath)
	if code != 0 {
		h.status(helperFailed, fmt.Sprintf("The driver's service could not be created (%d): %s", code, maskText(out)))
		return ExitBadDriver, false
	}
	h.log("libusb0 service created")
	return ExitOK, true
}

// removeServiceIfUnused takes the service and the file away once no session has
// the driver as a device's filter.
func removeServiceIfUnused(log func(string)) {
	for _, path := range journals() {
		if j, ok := readJournal(path); ok && j.FiltersSet {
			return
		}
	}
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Services\`+driverServiceName, registry.QUERY_VALUE)
	service := false
	if err == nil {
		image, _, ierr := key.GetStringValue("ImagePath")
		key.Close()
		if ierr == nil && !equalFold(image, driverImagePath) {
			return
		}
		service = true
	}
	if service {
		runTool(filepath.Join(system32(), "sc.exe"), "stop", driverServiceName)
		runTool(filepath.Join(system32(), "sc.exe"), "delete", driverServiceName)
	}
	systemCopy := filepath.Join(system32(), "drivers", driverFileName)
	if err := os.Remove(systemCopy); err == nil {
		log("driver file removed")
	}
}

func (h *driverHelper) waitStarted() {
	for i := 0; i < 40 && !devtreeStarted(h.device); i++ {
		time.Sleep(250 * time.Millisecond)
	}
}

func (h *driverHelper) pnpUtil(verb, id string) int {
	code, out := runTool(filepath.Join(system32(), "pnputil.exe"), verb, id)
	if out != "" {
		h.log(fmt.Sprintf("pnputil %s -> %d: %s", verb, code, maskText(firstLines(out, 2))))
	}
	return code
}

func firstLines(text string, n int) string {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	var kept []string
	for _, line := range lines {
		if line = strings.TrimSpace(line); line != "" {
			kept = append(kept, line)
		}
		if len(kept) >= n+1 {
			break
		}
	}
	if len(kept) > 1 {
		kept = kept[1:]
	}
	return strings.Join(kept, " ")
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func sha256File(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func containsFold(list []string, v string) bool {
	for _, item := range list {
		if equalFold(item, v) {
			return true
		}
	}
	return false
}

var errNotElevated = errors.New("usb: an administrator's rights are needed")
