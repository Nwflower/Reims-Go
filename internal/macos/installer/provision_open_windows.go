//go:build windows

package installer

import (
	"errors"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

type winFileBasicInfo struct {
	CreationTime   int64
	LastAccessTime int64
	LastWriteTime  int64
	ChangeTime     int64
	FileAttributes uint32
	_              uint32
}

func validateWindowsRegularHandle(f *os.File) (os.FileInfo, error) {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &info); err != nil {
		return nil, err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return nil, errProvisionSymlink
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		return nil, errProvisionNotRegular
	}
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, errProvisionNotRegular
	}
	return st, nil
}

func clearReadOnlyNoFollowWindows(root *os.Root, vmDir, name string) error {
	// Resolve the directory handle's final path so even if vmDir was renamed
	// concurrently, we address the pinned directory rather than a swapped path.
	dirFile, err := root.Open(".")
	if err != nil {
		return err
	}
	var buf [windows.MAX_LONG_PATH]uint16
	n, err := windows.GetFinalPathNameByHandle(windows.Handle(dirFile.Fd()), &buf[0], uint32(len(buf)), 0)
	_ = dirFile.Close()
	targetDir := vmDir
	if err == nil && n > 0 && int(n) < len(buf) {
		targetDir = windows.UTF16ToString(buf[:n])
	}
	fullPath := filepath.Join(targetDir, name)
	p16, err := windows.UTF16PtrFromString(fullPath)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(
		p16,
		windows.FILE_READ_ATTRIBUTES|windows.FILE_WRITE_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		return err
	}
	defer func() { _ = windows.CloseHandle(h) }()

	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return errProvisionSymlink
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		return errProvisionNotRegular
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_READONLY == 0 {
		return nil
	}
	attrs := info.FileAttributes &^ windows.FILE_ATTRIBUTE_READONLY
	if attrs == 0 {
		attrs = windows.FILE_ATTRIBUTE_NORMAL
	}
	basic := winFileBasicInfo{FileAttributes: attrs}
	return windows.SetFileInformationByHandle(
		h,
		windows.FileBasicInfo,
		(*byte)(unsafe.Pointer(&basic)),
		uint32(unsafe.Sizeof(basic)),
	)
}

func openProvisionRegularWrite(root *os.Root, vmDir, name string) (*os.File, os.FileInfo, error) {
	flags := os.O_WRONLY | windows.O_FILE_FLAG_OPEN_REPARSE_POINT
	f, err := root.OpenFile(name, flags, 0)
	if errors.Is(err, os.ErrPermission) {
		if cerr := clearReadOnlyNoFollowWindows(root, vmDir, name); cerr != nil {
			if errors.Is(cerr, errProvisionSymlink) || errors.Is(cerr, errProvisionNotRegular) {
				return nil, nil, cerr
			}
		} else {
			f, err = root.OpenFile(name, flags, 0)
		}
	}
	if err != nil {
		if st, lerr := root.Lstat(name); lerr == nil {
			if st.Mode()&os.ModeSymlink != 0 {
				return nil, nil, errProvisionSymlink
			}
			if !st.Mode().IsRegular() {
				return nil, nil, errProvisionNotRegular
			}
		}
		return nil, nil, err
	}
	st, verr := validateWindowsRegularHandle(f)
	if verr != nil {
		_ = f.Close()
		return nil, nil, verr
	}
	return f, st, nil
}

func openProvisionMarkerWrite(root *os.Root, name string) (*os.File, error) {
	// Never pass O_TRUNC before validating that the opened handle is not a
	// symlink/reparse point or directory.
	f, err := root.OpenFile(name, os.O_CREATE|os.O_WRONLY|windows.O_FILE_FLAG_OPEN_REPARSE_POINT, 0o600)
	if err != nil {
		return nil, err
	}
	if _, verr := validateWindowsRegularHandle(f); verr != nil {
		_ = f.Close()
		return nil, verr
	}
	if err := f.Truncate(0); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}
