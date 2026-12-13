//go:build windows

// SPDX-License-Identifier: GPL-2.0-or-later

package usb

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows' disk and volume control codes, and the few calls around them.
const (
	ioctlStorageGetDeviceNumber = 0x2D1080
	ioctlStorageQueryProperty   = 0x2D1400
	ioctlDiskGetDriveGeometryEx = 0x700A0
	ioctlDiskGetLengthInfo      = 0x7405C
	ioctlDiskUpdateProperties   = 0x70140
	ioctlDiskGetAttributes      = 0x700F0
	ioctlDiskSetAttributes      = 0x7C0F4
	ioctlVolumeGetDiskExtents   = 0x560000
	ioctlLockVolume             = 0x90018
	ioctlUnlockVolume           = 0x9001C
	ioctlDismountVolume         = 0x90020

	busTypeUSB       = 7
	attributeOffline = 1
)

// diskGoneError says the disk behind a store is no longer there (unplugged, its
// medium taken out): the session ends.
type diskGoneError struct{ message string }

func (e *diskGoneError) Error() string { return e.message }

// diskGone reports whether a Win32 error means the disk is no longer there, or
// its medium is out.
func diskGone(err error) bool {
	var errno windows.Errno
	if !errors.As(err, &errno) {
		return false
	}
	switch uint32(errno) {
	case 21, 55, 433, 1167, 2, 3, 1110, 1112:
		return true
	}
	return false
}

// diskError wraps a Win32 error with what was being done, and says when the disk
// has gone.
func diskError(err error, what string) error {
	if err == nil {
		return nil
	}
	message := fmt.Sprintf("%s: %v", what, err)
	if diskGone(err) {
		return &diskGoneError{message: message}
	}
	return errors.New(message)
}

// openDevice opens a disk, volume or interface path. Access 0 reads properties
// without an administrator; read or write needs one.
func openDevice(path string, read, write, overlapped bool) (windows.Handle, error) {
	const (
		genericRead  = 0x80000000
		genericWrite = 0x40000000
		shareRead    = 1
		shareWrite   = 2
		openExisting = 3
		fileOverlap  = 0x40000000
	)
	var access uint32
	if read {
		access |= genericRead
	}
	if write {
		access |= genericWrite
	}
	flags := uint32(0)
	if overlapped {
		flags = fileOverlap
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	h, err := windows.CreateFile(p, access, shareRead|shareWrite, nil, openExisting, flags, 0)
	if err != nil {
		return 0, diskError(err, "opening "+path)
	}
	return h, nil
}

// control runs one control request and returns the answer's bytes.
func control(handle windows.Handle, code uint32, input []byte, outSize int) ([]byte, error) {
	out := make([]byte, outSize)
	var done uint32
	err := windows.DeviceIoControl(handle, code, bytePtr(input), uint32(len(input)),
		bytePtr(out), uint32(len(out)), &done, nil)
	if err != nil {
		return nil, err
	}
	if int(done) > len(out) {
		done = uint32(len(out))
	}
	return out[:done], nil
}

// tryControl runs one control request and answers whether it was accepted.
func tryControl(handle windows.Handle, code uint32, input []byte, outSize int) ([]byte, error) {
	out := make([]byte, outSize)
	var done uint32
	err := windows.DeviceIoControl(handle, code, bytePtr(input), uint32(len(input)),
		bytePtr(out), uint32(len(out)), &done, nil)
	if err != nil {
		return nil, err
	}
	if int(done) > len(out) {
		done = uint32(len(out))
	}
	return out[:done], nil
}

// geometry is the disk's size and logical sector size; it works on a handle
// without access rights.
func geometry(handle windows.Handle) (int64, int, error) {
	g, err := control(handle, ioctlDiskGetDriveGeometryEx, nil, 256)
	if err != nil {
		return 0, 0, diskError(err, "reading the disk's geometry")
	}
	if len(g) < 32 {
		return 0, 0, errors.New("usb: the disk's geometry is short")
	}
	return int64(binary.LittleEndian.Uint64(g[24:])), int(int32(binary.LittleEndian.Uint32(g[20:]))), nil
}

// deviceNumber is the number Windows gives the disk.
func deviceNumber(handle windows.Handle) (int, error) {
	b, err := control(handle, ioctlStorageGetDeviceNumber, nil, 12)
	if err != nil {
		return 0, diskError(err, "reading the disk's number")
	}
	if len(b) < 8 {
		return 0, errors.New("usb: the disk's number is short")
	}
	return int(int32(binary.LittleEndian.Uint32(b[4:]))), nil
}

// attributes is the disk's attributes word (bit 0 offline, bit 1 read-only).
func attributes(handle windows.Handle) (uint64, error) {
	b, err := control(handle, ioctlDiskGetAttributes, nil, 16)
	if err != nil {
		return 0, diskError(err, "reading the disk's attributes")
	}
	if len(b) < 16 {
		return 0, errors.New("usb: the disk's attributes are short")
	}
	return binary.LittleEndian.Uint64(b[8:]), nil
}

// setOffline sets or clears the offline attribute until Windows restarts or the
// disk is plugged in again (not persistent).
func setOffline(handle windows.Handle, offline bool) error {
	input := make([]byte, 40)
	binary.LittleEndian.PutUint32(input, 40)
	input[4] = 0 // Persist: no
	if offline {
		binary.LittleEndian.PutUint64(input[8:], attributeOffline)
	}
	binary.LittleEndian.PutUint64(input[16:], attributeOffline)
	what := "bringing the disk online"
	if offline {
		what = "taking the disk offline"
	}
	if _, err := control(handle, ioctlDiskSetAttributes, input, 0); err != nil {
		return diskError(err, what)
	}
	return nil
}

// volumeDisks is the numbers of the disks a volume lies on.
func volumeDisks(handle windows.Handle) []int {
	b, err := tryControl(handle, ioctlVolumeGetDiskExtents, nil, 8+24*32)
	if err != nil || len(b) < 8 {
		return nil
	}
	count := int(int32(binary.LittleEndian.Uint32(b)))
	if count > (len(b)-8)/24 {
		count = (len(b) - 8) / 24
	}
	seen := map[int]bool{}
	var out []int
	for i := 0; i < count; i++ {
		n := int(int32(binary.LittleEndian.Uint32(b[8+24*i:])))
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

// volumes lists every volume's name (\\?\Volume{…}\), with or without a drive
// letter.
func volumes() []string {
	name := make([]uint16, 64)
	h, err := windows.FindFirstVolume(&name[0], uint32(len(name)))
	if err != nil {
		return nil
	}
	defer windows.FindVolumeClose(h)
	var out []string
	for {
		out = append(out, trimNul(string(utf16.Decode(name))))
		for i := range name {
			name[i] = 0
		}
		if err := windows.FindNextVolume(h, &name[0], uint32(len(name))); err != nil {
			return out
		}
	}
}

// volumePaths is the drive letters and folders a volume is mounted at.
func volumePaths(volume string) []string {
	p, err := windows.UTF16PtrFromString(volume)
	if err != nil {
		return nil
	}
	buf := make([]uint16, 1024)
	if err := windows.GetVolumePathNamesForVolumeName(p, &buf[0], uint32(len(buf)), nil); err != nil {
		return nil
	}
	return splitNul(string(utf16.Decode(buf)))
}

// volumeOf is the volume (\\?\Volume{…}\) a path lies on, or "".
func volumeOf(path string) string {
	file, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return ""
	}
	root := make([]uint16, 1024)
	if err := windows.GetVolumePathName(file, &root[0], uint32(len(root))); err != nil {
		return ""
	}
	mount, err := windows.UTF16PtrFromString(trimNul(string(utf16.Decode(root))))
	if err != nil {
		return ""
	}
	name := make([]uint16, 64)
	if err := windows.GetVolumeNameForVolumeMountPoint(mount, &name[0], uint32(len(name))); err != nil {
		return ""
	}
	return trimNul(string(utf16.Decode(name)))
}

// kernelName is the kernel's name of a volume, such as \Device\HarddiskVolume3.
func kernelName(volume string) string {
	// "\\?\Volume{…}\" → "Volume{…}"
	target := strings.TrimSuffix(volume[4:], `\`)
	if len(target) < 1 {
		return ""
	}
	p, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return ""
	}
	buf := make([]uint16, 512)
	n, err := windows.QueryDosDevice(p, &buf[0], uint32(len(buf)))
	if err != nil || n == 0 {
		return ""
	}
	return strings.Split(string(utf16.Decode(buf[:n])), "\x00")[0]
}

// interfaces lists the paths of every present interface of a class (disks:
// GUID_DEVINTERFACE_DISK).
func interfaces(class windows.GUID) []string {
	for attempt := 0; attempt < 4; attempt++ {
		var length uint32
		rc, _, _ := procCMGetDeviceInterfaceListSize.Call(uintptr(unsafe.Pointer(&length)),
			uintptr(unsafe.Pointer(&class)), 0, 0)
		if rc != crSuccess || length == 0 {
			return nil
		}
		buf := make([]uint16, length)
		rc, _, _ = procCMGetDeviceInterfaceList.Call(uintptr(unsafe.Pointer(&class)), 0,
			uintptr(unsafe.Pointer(&buf[0])), uintptr(length), 0)
		if rc == crBufferSmall {
			continue // a disk arrived between the two calls
		}
		if rc != crSuccess {
			return nil
		}
		return splitNul(string(utf16.Decode(buf)))
	}
	return nil
}

// interfaceInstance is the device instance an interface belongs to.
func interfaceInstance(path string) string {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return ""
	}
	key := devPropKey{guidOf("78c34fc8-104a-4aca-9ea4-524d52996e57"), 256}
	var size uint32
	var typ uint32
	rc, _, _ := procCMGetDeviceInterfaceProperty.Call(uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&key)),
		uintptr(unsafe.Pointer(&typ)), 0, uintptr(unsafe.Pointer(&size)), 0)
	if rc != crBufferSmall || size == 0 {
		return ""
	}
	buf := make([]byte, size)
	rc, _, _ = procCMGetDeviceInterfaceProperty.Call(uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&key)),
		uintptr(unsafe.Pointer(&typ)), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)), 0)
	if rc != crSuccess || typ != devPropTypeString {
		return ""
	}
	return trimNul(decodeUTF16(buf))
}

// usbAncestor is the nearest USB device (not an interface of one) above a
// device in the tree, or "".
func usbAncestor(instance string) string {
	node, ok := devtreeLocate(instance, false)
	if !ok {
		return ""
	}
	for depth := 0; depth < 12; depth++ {
		var parent uint32
		rc, _, _ := procCMGetParent.Call(uintptr(unsafe.Pointer(&parent)), uintptr(node), 0)
		if rc != crSuccess {
			return ""
		}
		node = parent
		id := devtreeID(node)
		if strings.HasPrefix(strings.ToUpper(id), `USB\VID_`) && !strings.Contains(strings.ToUpper(id), "&MI_") {
			return id
		}
	}
	return ""
}

var (
	procCMGetDeviceInterfaceListSize = modCfgMgr32.NewProc("CM_Get_Device_Interface_List_SizeW")
	procCMGetDeviceInterfaceList     = modCfgMgr32.NewProc("CM_Get_Device_Interface_ListW")
	procCMGetDeviceInterfaceProperty = modCfgMgr32.NewProc("CM_Get_Device_Interface_PropertyW")
	procCMGetParent                  = modCfgMgr32.NewProc("CM_Get_Parent")
)
