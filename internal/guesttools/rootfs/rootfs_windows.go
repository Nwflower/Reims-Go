package rootfs

import (
	"os"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// ClipboardDriveType is overridden in tests to exercise drive-type filtering.
var ClipboardDriveType = windows.GetDriveType

// CheckClipboardDrive ensures root identifies an ordinary local volume.
func CheckClipboardDrive(root string) error {
	// Only ordinary drive letters can identify a local clipboard volume.
	if _, ok := NormalizeDriveLetter(root); !ok {
		return os.ErrPermission
	}
	ptr, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return err
	}
	switch ClipboardDriveType(ptr) {
	case windows.DRIVE_FIXED, windows.DRIVE_REMOVABLE, windows.DRIVE_RAMDISK, windows.DRIVE_CDROM:
		return nil
	default:
		return os.ErrPermission
	}
}

func finalWindowsPath(f *os.File) (string, error) {
	buf := make([]uint16, windows.MAX_PATH)
	for {
		n, err := windows.GetFinalPathNameByHandle(windows.Handle(f.Fd()), &buf[0], uint32(len(buf)), 0)
		if err != nil {
			return "", err
		}
		if n < uint32(len(buf)) {
			name := windows.UTF16ToString(buf[:n])
			if unc, ok := strings.CutPrefix(name, `\\?\UNC\`); ok {
				return `\\` + unc, nil
			}
			return strings.TrimPrefix(name, `\\?\`), nil
		}
		buf = make([]uint16, n)
	}
}

func canonicalExistingPath(name string) (string, error) {
	f, err := os.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return finalWindowsPath(f)
}

// CheckSharedRootPath verifies that root still resolves to canonical.
func CheckSharedRootPath(root *os.Root, canonical string) error {
	f, err := root.Open(".")
	if err != nil {
		return err
	}
	defer f.Close()
	resolved, err := finalWindowsPath(f)
	if err != nil {
		return err
	}
	if resolved != canonical {
		return os.ErrPermission
	}
	return nil
}

func checkIrregularEntry(root *os.Root, name string) error {
	f, err := root.OpenFile(name, os.O_RDONLY|windows.O_FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	var info struct {
		attributes uint32
		reparseTag uint32
	}
	if err := windows.GetFileInformationByHandleEx(windows.Handle(f.Fd()), windows.FileAttributeTagInfo,
		(*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		return err
	}
	if isReparseTagNameSurrogate(info.reparseTag) {
		return os.ErrPermission
	}
	return nil
}

func isReparseTagNameSurrogate(tag uint32) bool {
	return tag&0x20000000 != 0
}

// IsSharedRegularFile reports whether mode describes an ordinary file eligible
// for shared folder synchronization (allowing cloud-placeholder reparse bits on Windows).
func IsSharedRegularFile(mode os.FileMode) bool {
	return (mode &^ os.ModeIrregular).IsRegular()
}
