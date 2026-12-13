//go:build windows

// SPDX-License-Identifier: GPL-2.0-or-later

package usb

import (
	"errors"
	"fmt"
	"time"

	"golang.org/x/sys/windows"
)

// errDiskInUse says Windows has a file or a window open on a volume of the disk:
// nothing was changed.
var errDiskInUse = errors.New("usb: a volume of the disk is in use")

// diskHold makes Windows let go of a disk's volumes and keeps it so until
// released, so that the disk can be written whole and nothing in Windows reads or
// writes it meanwhile. Each volume is locked (which fails while anything has a
// file open on it, and then nothing is changed) and dismounted; the locks are
// held. With offline the disk is also taken offline, not persistently: then
// Windows mounts nothing on it either, not even partitions the guest makes.
// Letting go asks Windows to read the disk's partition table again, so what the
// guest changed is seen. Needs an administrator.
type diskHold struct {
	disk int
	log  func(string)

	locked      []lockedVolume
	tookOffline bool
	released    bool
}

type lockedVolume struct {
	name   string
	handle windows.Handle
}

// takeDisk locks and dismounts a disk's volumes, and takes the disk offline when
// asked. beforeOffline writes the recovery journal first.
func takeDisk(disk int, vols []volumeEntry, offline bool, log func(string), beforeOffline func()) (*diskHold, error) {
	hold := &diskHold{disk: disk, log: log}
	fail := func(err error) (*diskHold, error) {
		hold.release()
		return nil, err
	}
	for _, v := range vols {
		if err := hold.lockVolume(v); err != nil {
			return fail(err)
		}
	}
	for _, v := range hold.locked {
		if _, err := tryControl(v.handle, ioctlDismountVolume, nil, 0); err != nil {
			return fail(diskError(err, "dismounting "+shortVolume(v.name)))
		}
	}
	if offline {
		h, err := openDevice(fmt.Sprintf(`\\.\PhysicalDrive%d`, disk), true, true, false)
		if err != nil {
			return fail(err)
		}
		attrs, err := attributes(h)
		switch {
		case err != nil:
			windows.CloseHandle(h)
			return fail(err)
		case attrs&attributeOffline != 0:
			log(fmt.Sprintf("disk %d is offline already; left as it is", disk))
			windows.CloseHandle(h)
		default:
			if beforeOffline != nil {
				beforeOffline()
			}
			serr := setOffline(h, true)
			windows.CloseHandle(h)
			if serr != nil {
				return fail(serr)
			}
			hold.tookOffline = true
			log(fmt.Sprintf("disk %d taken offline (not persistent)", disk))
		}
	}
	log(fmt.Sprintf("disk %d: %d volume(s) locked and dismounted", disk, len(vols)))
	return hold, nil
}

func (h *diskHold) lockVolume(v volumeEntry) error {
	handle, err := openDevice(trimVolume(v.Name), true, true, false)
	if err != nil {
		var gone *diskGoneError
		if errors.As(err, &gone) {
			h.log(shortVolume(v.Name) + " has gone; nothing to lock")
			return nil
		}
		return err
	}
	for attempt := 0; ; attempt++ {
		if _, err := tryControl(handle, ioctlLockVolume, nil, 0); err == nil {
			break
		} else if attempt < 10 && isSharingError(err) {
			// Explorer, the indexer or an antivirus may hold a volume for a moment
			// after it appeared.
			time.Sleep(300 * time.Millisecond)
			continue
		} else if isSharingError(err) {
			windows.CloseHandle(handle)
			return fmt.Errorf("%w: %s could not be locked; something has a file open on it", errDiskInUse, shortVolume(v.Name))
		} else {
			windows.CloseHandle(handle)
			return diskError(err, "locking "+shortVolume(v.Name))
		}
	}
	h.locked = append(h.locked, lockedVolume{name: v.Name, handle: handle})
	return nil
}

func isSharingError(err error) bool {
	var errno windows.Errno
	if !errors.As(err, &errno) {
		return false
	}
	return uint32(errno) == 5 || uint32(errno) == 32
}

func trimVolume(name string) string {
	for len(name) > 0 && (name[len(name)-1] == '\\' || name[len(name)-1] == '/') {
		name = name[:len(name)-1]
	}
	return name
}

func shortVolume(volume string) string {
	if len(volume) > 20 {
		return "volume " + volume[11:19] + "…"
	}
	return volume
}

// release gives the disk back to Windows: online again if this hold took it
// offline, the volumes unlocked, the partition table read again.
func (h *diskHold) release() {
	if h == nil || h.released {
		return
	}
	h.released = true
	if h.tookOffline {
		if err := onlineDisk(h.disk, h.log); err != nil {
			h.log(fmt.Sprintf("disk %d could not be brought online: %v", h.disk, err))
		} else {
			h.tookOffline = false
		}
	}
	for _, v := range h.locked {
		_, _ = tryControl(v.handle, ioctlUnlockVolume, nil, 0)
		windows.CloseHandle(v.handle)
	}
	if len(h.locked) > 0 {
		h.log(fmt.Sprintf("disk %d: %d volume(s) unlocked", h.disk, len(h.locked)))
	}
	h.locked = nil
	rescanDisk(h.disk, h.log)
}

// onlineDisk brings a disk online (not persistently); for a hold's end and for
// recovery after a helper that was stopped.
func onlineDisk(disk int, log func(string)) error {
	h, err := openDevice(fmt.Sprintf(`\\.\PhysicalDrive%d`, disk), true, true, false)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	var last error
	for attempt := 0; attempt < 5; attempt++ {
		if last = setOffline(h, false); last == nil {
			log(fmt.Sprintf("disk %d online again", disk))
			return nil
		}
		time.Sleep(300 * time.Millisecond)
	}
	return last
}

// rescanDisk asks Windows to read the disk's partition table again, so that
// partitions the guest made or removed are seen.
func rescanDisk(disk int, log func(string)) {
	h, err := openDevice(fmt.Sprintf(`\\.\PhysicalDrive%d`, disk), true, false, false)
	if err != nil {
		log(fmt.Sprintf("disk %d: not rescanned: %v", disk, err))
		return
	}
	defer windows.CloseHandle(h)
	if _, err := tryControl(h, ioctlDiskUpdateProperties, nil, 0); err != nil {
		log(fmt.Sprintf("disk %d: the partition table was not read again", disk))
	}
}

// diskIsOffline reports whether the disk is offline now.
func diskIsOffline(disk int) bool {
	h, err := openDevice(fmt.Sprintf(`\\.\PhysicalDrive%d`, disk), false, false, false)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	attrs, err := attributes(h)
	return err == nil && attrs&attributeOffline != 0
}
