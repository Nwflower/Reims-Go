//go:build windows

package installer

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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

func winUTF16Path(path string) (*uint16, error) {
	clean := filepath.Clean(path)
	if len(clean) >= 248 && filepath.IsAbs(clean) && !strings.HasPrefix(clean, `\\?\`) {
		if strings.HasPrefix(clean, `\\`) {
			clean = `\\?\UNC\` + strings.TrimPrefix(clean, `\\`)
		} else {
			clean = `\\?\` + clean
		}
	}
	return windows.UTF16PtrFromString(clean)
}

func isWinNotExist(err error) bool {
	return errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND)
}

func winFileState(info windows.ByHandleFileInformation) ProvisionFileState {
	return ProvisionFileState{Exists: true, Volume: uint64(info.VolumeSerialNumber), File: uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow)}
}

func openProvisionDir(vmDir string, expected *ProvisionFileState) (windows.Handle, error) {
	ptr, err := winUTF16Path(vmDir)
	if err != nil {
		return 0, err
	}
	dir, err := windows.CreateFile(ptr, windows.FILE_READ_ATTRIBUTES|windows.FILE_TRAVERSE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if isWinNotExist(err) {
		if expected != nil && expected.Exists {
			return 0, fmt.Errorf("%w: %s", errProvisionChanged, vmDir)
		}
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var info windows.ByHandleFileInformation
	err = windows.GetFileInformationByHandle(dir, &info)
	if err == nil && (info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0) {
		err = fmt.Errorf("%w: VM directory %s is not a real directory", errProvisionUnsafeFile, vmDir)
	}
	if err == nil && expected != nil && winFileState(info) != *expected {
		err = fmt.Errorf("%w: %s", errProvisionChanged, vmDir)
	}
	if err != nil {
		windows.CloseHandle(dir)
		return 0, err
	}
	return dir, nil
}

func openProvisionFileAt(dir windows.Handle, name string, access, share, disposition uint32) (windows.Handle, error) {
	ntName, err := windows.NewNTUnicodeString(name)
	if err != nil {
		return 0, err
	}
	attrs := windows.OBJECT_ATTRIBUTES{RootDirectory: dir, ObjectName: ntName, Attributes: windows.OBJ_CASE_INSENSITIVE}
	attrs.Length = uint32(unsafe.Sizeof(attrs))
	var h windows.Handle
	var status windows.IO_STATUS_BLOCK
	err = windows.NtCreateFile(&h, access|windows.SYNCHRONIZE, &attrs, &status, nil,
		windows.FILE_ATTRIBUTE_NORMAL, share, disposition, windows.FILE_OPEN_REPARSE_POINT|windows.FILE_SYNCHRONOUS_IO_NONALERT, 0, 0)
	if ntErr, ok := err.(windows.NTStatus); ok {
		return 0, ntErr.Errno()
	}
	return h, err
}

func verifyExclusiveDiskFileHandle(h windows.Handle, path string, expected *ProvisionFileState) (windows.ByHandleFileInformation, error) {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return info, fmt.Errorf("inspect provisioning file %s: %w", path, err)
	}
	if expected != nil && winFileState(info) != *expected {
		return info, fmt.Errorf("%w: %s", errProvisionChanged, path)
	}
	ft, err := windows.GetFileType(h)
	if err != nil || ft != windows.FILE_TYPE_DISK || info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY) != 0 {
		return info, fmt.Errorf("%w: %s is not a regular disk file", errProvisionUnsafeFile, path)
	}
	if info.NumberOfLinks != 1 {
		return info, fmt.Errorf("%w: %s has %d hard links", errProvisionUnsafeFile, path, info.NumberOfLinks)
	}
	return info, nil
}

func clearWinReadOnlyIfExclusive(dir windows.Handle, path string, expected ProvisionFileState) error {
	h, err := openProvisionFileAt(dir, ProvisionImageFilename, windows.FILE_READ_ATTRIBUTES|windows.FILE_WRITE_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, windows.FILE_OPEN)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	info, err := verifyExclusiveDiskFileHandle(h, path, &expected)
	if err != nil {
		return err
	}
	attrs := info.FileAttributes &^ windows.FILE_ATTRIBUTE_READONLY
	if attrs == 0 {
		attrs = windows.FILE_ATTRIBUTE_NORMAL
	}
	basic := winFileBasicInfo{FileAttributes: attrs}
	return windows.SetFileInformationByHandle(h, windows.FileBasicInfo, (*byte)(unsafe.Pointer(&basic)), uint32(unsafe.Sizeof(basic)))
}

func secureRemoveProvisionImageOS(vmDir string, expected *provisionWipeState) error {
	var directory, image *ProvisionFileState
	if expected != nil {
		directory, image = &expected.directory, &expected.image
	}
	dir, err := openProvisionDir(vmDir, directory)
	if err != nil || dir == 0 {
		return err
	}
	defer windows.CloseHandle(dir)

	path := ProvisionImagePath(vmDir)
	inspect := func(share uint32) (windows.Handle, error) {
		return openProvisionFileAt(dir, ProvisionImageFilename, windows.FILE_READ_ATTRIBUTES, share, windows.FILE_OPEN)
	}
	const shareAll = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	h, err := inspect(shareAll)
	if isWinNotExist(err) {
		if image != nil && image.Exists {
			return fmt.Errorf("%w: %s", errProvisionChanged, path)
		}
		return finishWinProvisionWipe(dir, path)
	}
	if err != nil {
		return err
	}
	info, err := verifyExclusiveDiskFileHandle(h, path, image)
	windows.CloseHandle(h)
	if err != nil {
		return err
	}
	identity := winFileState(info)
	markPending := func(wipeErr error) error {
		h, err := inspect(windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE)
		if err != nil {
			return errors.Join(wipeErr, err)
		}
		defer windows.CloseHandle(h)
		if _, err := verifyExclusiveDiskFileHandle(h, path, &identity); err != nil {
			return errors.Join(wipeErr, err)
		}
		return errors.Join(wipeErr, clearWinProvisionMarkers(dir, true))
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_READONLY != 0 {
		if err := clearWinReadOnlyIfExclusive(dir, path, identity); err != nil {
			if errors.Is(err, errProvisionUnsafeFile) || errors.Is(err, errProvisionChanged) {
				return err
			}
			return markPending(fmt.Errorf("clear read-only attribute on provisioning image: %w", err))
		}
	}
	h, err = openProvisionFileAt(dir, ProvisionImageFilename, windows.GENERIC_WRITE|windows.FILE_READ_ATTRIBUTES|windows.DELETE, 0, windows.FILE_OPEN)
	if err != nil {
		return markPending(fmt.Errorf("open provisioning image for secure wipe: %w", err))
	}
	info, err = verifyExclusiveDiskFileHandle(h, path, &identity)
	if err != nil {
		windows.CloseHandle(h)
		return err
	}
	f := os.NewFile(uintptr(h), path)
	size := int64(info.FileSizeHigh)<<32 | int64(info.FileSizeLow)
	wipeErr := zeroFillFile(f, size)
	if wipeErr == nil {
		wipeErr = deleteWinProvisionHandle(h)
	}
	if err := errors.Join(wipeErr, f.Close()); err != nil {
		return markPending(err)
	}
	return finishWinProvisionWipe(dir, path)
}

func lockWinProvisionState(dir windows.Handle) (func(), error) {
	h, err := openProvisionFileAt(dir, provisionStateLockFilename,
		windows.GENERIC_READ|windows.GENERIC_WRITE|windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, windows.FILE_OPEN_IF)
	if err != nil {
		return nil, err
	}
	if _, err := verifyExclusiveDiskFileHandle(h, provisionStateLockFilename, nil); err != nil {
		windows.CloseHandle(h)
		return nil, err
	}
	if err := windows.LockFileEx(h, windows.LOCKFILE_EXCLUSIVE_LOCK, 0, 1, 0, new(windows.Overlapped)); err != nil {
		windows.CloseHandle(h)
		return nil, err
	}
	return func() {
		_ = windows.UnlockFileEx(h, 0, 1, 0, new(windows.Overlapped))
		_ = windows.CloseHandle(h)
	}, nil
}

func withProvisionStateLock(vmDir string, fn func() error) error {
	dir, err := openProvisionDir(vmDir, nil)
	if err != nil {
		return err
	}
	if dir == 0 {
		return fmt.Errorf("VM directory %s does not exist", vmDir)
	}
	defer windows.CloseHandle(dir)
	unlock, err := lockWinProvisionState(dir)
	if err != nil {
		return err
	}
	defer unlock()
	return fn()
}

func finishWinProvisionWipe(dir windows.Handle, path string) error {
	if beforeFinishProvisionWipe != nil {
		beforeFinishProvisionWipe()
	}
	unlock, err := lockWinProvisionState(dir)
	if err != nil {
		return err
	}
	defer unlock()
	h, err := openProvisionFileAt(dir, ProvisionImageFilename, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, windows.FILE_OPEN)
	if isWinNotExist(err) {
		return clearWinProvisionMarkers(dir, false)
	}
	if err != nil {
		return err
	}
	windows.CloseHandle(h)
	return fmt.Errorf("%w: %s was republished during secure wipe", errProvisionChanged, path)
}

func deleteWinProvisionHandle(h windows.Handle) error {
	deleteFile := byte(1)
	return windows.SetFileInformationByHandle(h, windows.FileDispositionInfo, &deleteFile, 1)
}

func clearWinProvisionMarkers(dir windows.Handle, pending bool) error {
	err := errors.Join(removeWinProvisionMarkerAt(dir, provisionStagedMarkerFilename), removeWinProvisionMarkerAt(dir, provisionReadyMarkerFilename))
	if pending {
		return errors.Join(err, writeWinProvisionMarkerAt(dir, provisionWipePendingFilename))
	}
	return errors.Join(err, removeWinProvisionMarkerAt(dir, provisionWipePendingFilename))
}

func writeWinProvisionMarkerAt(dir windows.Handle, name string) error {
	h, err := openProvisionFileAt(dir, name, windows.GENERIC_WRITE|windows.FILE_READ_ATTRIBUTES, 0, windows.FILE_OPEN_IF)
	if err != nil {
		return err
	}
	if _, err := verifyExclusiveDiskFileHandle(h, name, nil); err != nil {
		windows.CloseHandle(h)
		return err
	}
	f := os.NewFile(uintptr(h), name)
	if err := f.Truncate(0); err != nil {
		f.Close()
		return err
	}
	_, err = f.Write([]byte("1\n"))
	return errors.Join(err, f.Close())
}

func removeWinProvisionMarkerAt(dir windows.Handle, name string) error {
	h, err := openProvisionFileAt(dir, name, windows.DELETE|windows.FILE_READ_ATTRIBUTES, 0, windows.FILE_OPEN)
	if isWinNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	if _, err := verifyExclusiveDiskFileHandle(h, name, nil); err != nil {
		return err
	}
	return deleteWinProvisionHandle(h)
}

func writeSafeProvisionMarker(vmDir, name string) error {
	dir, err := openProvisionDir(vmDir, nil)
	if err != nil || dir == 0 {
		return err
	}
	defer windows.CloseHandle(dir)
	return writeWinProvisionMarkerAt(dir, name)
}

func removeSafeProvisionMarker(vmDir, name string) error {
	dir, err := openProvisionDir(vmDir, nil)
	if err != nil || dir == 0 {
		return err
	}
	defer windows.CloseHandle(dir)
	return removeWinProvisionMarkerAt(dir, name)
}
