//go:build windows

package installer

import (
	"errors"
	"fmt"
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

type winFileDispositionInfo struct {
	DeleteFile byte
}

func lockProvisionRoot(_ *os.Root) (func(), error) {
	return func() {}, nil
}

func hasStaleStagedProvisionFilesInRoot(_ *os.Root, _ string) bool {
	return false
}

func checkUnverifiedStagedProvisionFilesInRoot(_ *os.Root, _ string) error {
	return nil
}

func validateWindowsRegularHandle(h windows.Handle, f *os.File) (os.FileInfo, error) {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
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

func pinnedDirPathWindows(root *os.Root, fallback string) string {
	dirFile, err := root.Open(".")
	if err != nil {
		return fallback
	}
	defer func() { _ = dirFile.Close() }()
	var buf [windows.MAX_LONG_PATH]uint16
	n, err := windows.GetFinalPathNameByHandle(windows.Handle(dirFile.Fd()), &buf[0], uint32(len(buf)), 0)
	if err == nil && n > 0 && int(n) < len(buf) {
		return windows.UTF16ToString(buf[:n])
	}
	return fallback
}

func clearReadOnlyNoFollowWindows(fullPath string) error {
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

func openProvisionRegularForWipe(root *os.Root, vmDir, name string) (*os.File, os.FileInfo, string, error) {
	fullPath := filepath.Join(pinnedDirPathWindows(root, vmDir), name)
	p16, err := windows.UTF16PtrFromString(fullPath)
	if err != nil {
		return nil, nil, "", err
	}
	openExclusive := func() (windows.Handle, error) {
		// Open exclusively with DELETE access and FILE_FLAG_OPEN_REPARSE_POINT
		// so symlinks are never followed and no concurrent writer can replace
		// the file between zeroing and handle-bound deletion.
		return windows.CreateFile(
			p16,
			windows.GENERIC_WRITE|windows.DELETE|windows.FILE_READ_ATTRIBUTES,
			0,
			nil,
			windows.OPEN_EXISTING,
			windows.FILE_FLAG_OPEN_REPARSE_POINT,
			0,
		)
	}
	h, err := openExclusive()
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		if cerr := clearReadOnlyNoFollowWindows(fullPath); cerr != nil {
			if errors.Is(cerr, errProvisionSymlink) || errors.Is(cerr, errProvisionNotRegular) {
				return nil, nil, "", cerr
			}
		} else {
			h, err = openExclusive()
		}
	}
	if err != nil {
		if st, lerr := root.Lstat(name); lerr == nil {
			if st.Mode()&os.ModeSymlink != 0 {
				return nil, nil, "", errProvisionSymlink
			}
			if !st.Mode().IsRegular() {
				return nil, nil, "", errProvisionNotRegular
			}
			// The entry still exists in the pinned root handle (for example if
			// vmDir was concurrently renamed after resolving its path); return
			// an error that does NOT unwrap to os.ErrNotExist so the caller
			// preserves the wipe-pending marker instead of treating it as gone.
			return nil, nil, "", fmt.Errorf("provisioning image exists in pinned directory but path open failed: %v", err)
		} else if errors.Is(lerr, os.ErrNotExist) {
			return nil, nil, "", os.ErrNotExist
		}
		return nil, nil, "", err
	}
	f := os.NewFile(uintptr(h), fullPath)
	st, verr := validateWindowsRegularHandle(h, f)
	if verr != nil {
		_ = f.Close()
		return nil, nil, "", verr
	}
	return f, st, name, nil
}

func abortWipeProvisionFile(_ *os.Root, f *os.File, _, _ string) {
	if f != nil {
		_ = f.Close()
	}
}

func wipeStaleStagedProvisionFiles(_ *os.Root, _ string) error {
	return nil
}

func hasStaleStagedProvisionFiles(_ string) bool {
	return false
}

func removeWipedProvisionFile(_ *os.Root, f *os.File, _ os.FileInfo, _ string) error {
	disp := winFileDispositionInfo{DeleteFile: 1}
	if err := windows.SetFileInformationByHandle(
		windows.Handle(f.Fd()),
		windows.FileDispositionInfo,
		(*byte)(unsafe.Pointer(&disp)),
		uint32(unsafe.Sizeof(disp)),
	); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func openProvisionMarkerWrite(root *os.Root, vmDir, name string) (*os.File, error) {
	fullPath := filepath.Join(pinnedDirPathWindows(root, vmDir), name)
	p16, err := windows.UTF16PtrFromString(fullPath)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(
		p16,
		windows.GENERIC_WRITE|windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_ALWAYS,
		windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(h), fullPath)
	if _, verr := validateWindowsRegularHandle(h, f); verr != nil {
		_ = f.Close()
		return nil, verr
	}
	if err := f.Truncate(0); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}
