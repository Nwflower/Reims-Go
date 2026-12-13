//go:build windows

// SPDX-License-Identifier: GPL-2.0-or-later

package usb

import (
	"encoding/binary"
	"errors"
	"fmt"
	"runtime"
	"sync/atomic"
	"unsafe"

	"golang.org/x/sys/windows"
)

// blockStore is the blocks of a disk as the NBD server serves them. Every offset
// and length the server passes is a whole number of sectors and lies inside the
// disk; the server checks that before it calls.
type blockStore interface {
	Length() int64
	SectorSize() int
	ReadOnly() bool
	ReadAt(offset int64, buf []byte) error
	WriteAt(offset int64, buf []byte) error
	Flush() error
	Close() error
}

// physicalDisk is a whole disk, \\.\PhysicalDriveN, as a block store: unbuffered
// overlapped I/O, so that nothing of the guest's stays in Windows' cache; the
// size and sector size are the disk's own. Writes to sectors of a volume Windows
// has mounted are refused by Windows, so the volumes are let go first
// (diskHold). An error that means the disk is no longer there becomes
// diskGoneError, which ends the session. Needs an administrator.
type physicalDisk struct {
	handle   windows.Handle
	number   int
	path     string
	length   int64
	sector   int
	readOnly bool
	// gone is set by any transfer that finds the disk no longer there and read
	// by the helper's polling loop, so it is atomic: the transfers of several
	// requests run at once, and the loop must see the write to end the session
	// without waiting for its own next poll.
	gone atomic.Bool
}

// openPhysicalDisk opens one whole disk.
func openPhysicalDisk(number int, readOnly bool) (*physicalDisk, error) {
	const (
		genericRead  = 0x80000000
		genericWrite = 0x40000000
		shareRead    = 1
		shareWrite   = 2
		openExisting = 3
		fileOverlap  = 0x40000000
		noBuffering  = 0x20000000
	)
	path := fmt.Sprintf(`\\.\PhysicalDrive%d`, number)
	access := uint32(genericRead)
	if !readOnly {
		access |= genericWrite
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, access, shareRead|shareWrite, nil, openExisting, fileOverlap|noBuffering, 0)
	if err != nil {
		return nil, diskError(err, "opening "+path)
	}
	d := &physicalDisk{handle: h, number: number, path: path, readOnly: readOnly}
	sector, err := sectorOf(h)
	if err != nil {
		windows.CloseHandle(h)
		return nil, err
	}
	d.sector = sector
	// The length IOCTL gives the usable size; the geometry's may be rounded to
	// whole cylinders on old disks.
	raw, err := control(h, ioctlDiskGetLengthInfo, nil, 8)
	if err != nil {
		windows.CloseHandle(h)
		return nil, diskError(err, "reading the disk's length")
	}
	if len(raw) < 8 {
		windows.CloseHandle(h)
		return nil, errors.New("usb: the disk's length is short")
	}
	d.length = int64(binary.LittleEndian.Uint64(raw)) / int64(sector) * int64(sector)
	if (sector != 512 && sector != 4096) || d.length <= 0 {
		windows.CloseHandle(h)
		return nil, fmt.Errorf("usb: the disk reports %d-byte sectors and %d bytes; not served", sector, d.length)
	}
	return d, nil
}

func sectorOf(h windows.Handle) (int, error) {
	g, err := control(h, ioctlDiskGetDriveGeometryEx, nil, 256)
	if err != nil {
		return 0, diskError(err, "reading the disk's geometry")
	}
	if len(g) < 24 {
		return 0, errors.New("usb: the disk's geometry is short")
	}
	return int(int32(binary.LittleEndian.Uint32(g[20:]))), nil
}

func (d *physicalDisk) Length() int64   { return d.length }
func (d *physicalDisk) SectorSize() int { return d.sector }
func (d *physicalDisk) ReadOnly() bool  { return d.readOnly }
func (d *physicalDisk) Gone() bool      { return d.gone.Load() }

func (d *physicalDisk) ReadAt(offset int64, buf []byte) error {
	if err := d.transfer(offset, buf, false); err != nil {
		return d.translate(err, "read", offset)
	}
	return nil
}

func (d *physicalDisk) WriteAt(offset int64, buf []byte) error {
	if d.readOnly {
		return errors.New("usb: the disk is served read-only")
	}
	if err := d.transfer(offset, buf, true); err != nil {
		return d.translate(err, "write", offset)
	}
	return nil
}

func (d *physicalDisk) Flush() error {
	if d.readOnly {
		return nil
	}
	if err := windows.FlushFileBuffers(d.handle); err != nil {
		return d.translate(err, "flush", 0)
	}
	return nil
}

func (d *physicalDisk) Close() error {
	return windows.CloseHandle(d.handle)
}

func (d *physicalDisk) translate(err error, what string, offset int64) error {
	if diskGone(err) {
		d.gone.Store(true)
		return &diskGoneError{message: fmt.Sprintf("%s at %d: %v", what, offset, err)}
	}
	return fmt.Errorf("%s at %d: %w", what, offset, err)
}

// transfer runs one unbuffered read or write, in a buffer aligned to a sector.
func (d *physicalDisk) transfer(offset int64, buf []byte, write bool) error {
	if len(buf) == 0 {
		return nil
	}
	aligned := alignSlice(buf, d.sector)
	if write {
		copy(aligned, buf)
	}

	var ov windows.Overlapped
	event, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(event)
	ov.HEvent = event
	ov.Offset = uint32(offset)
	ov.OffsetHigh = uint32(offset >> 32)

	var done uint32
	if write {
		err = windows.WriteFile(d.handle, aligned, &done, &ov)
	} else {
		err = windows.ReadFile(d.handle, aligned, &done, &ov)
	}
	if err == windows.ERROR_IO_PENDING {
		if _, werr := windows.WaitForSingleObject(event, windows.INFINITE); werr != nil {
			return werr
		}
		err = windows.GetOverlappedResult(d.handle, &ov, &done, false)
	}
	runtime.KeepAlive(aligned)
	if err != nil {
		return err
	}
	if !write {
		if int(done) < len(buf) {
			return fmt.Errorf("the disk ended at %d", offset+int64(done))
		}
		copy(buf, aligned)
	}
	return nil
}

// alignSlice returns a window of a new buffer with the same length as buf,
// starting at a sector boundary, as unbuffered I/O needs.
func alignSlice(buf []byte, sector int) []byte {
	if sector <= 0 {
		sector = 512
	}
	raw := make([]byte, len(buf)+sector)
	base := uintptr(unsafe.Pointer(&raw[0]))
	offset := int((uintptr(sector) - base%uintptr(sector)) % uintptr(sector))
	return raw[offset : offset+len(buf)]
}
