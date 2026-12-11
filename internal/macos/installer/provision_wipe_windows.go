//go:build windows

package installer

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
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

func winProvisionPath(path string) string {
	clean := filepath.Clean(path)
	if len(clean) >= 248 && filepath.IsAbs(clean) && !strings.HasPrefix(clean, `\\?\`) {
		if strings.HasPrefix(clean, `\\`) {
			clean = `\\?\UNC\` + strings.TrimPrefix(clean, `\\`)
		} else {
			clean = `\\?\` + clean
		}
	}
	return clean
}

func isWinNotExist(err error) bool {
	return errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND)
}

func winFileState(info windows.ByHandleFileInformation) ProvisionFileState {
	return ProvisionFileState{Exists: true, Volume: uint64(info.VolumeSerialNumber), File: uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow)}
}

// ResolveProvisionDirectory returns the filesystem path of the VM directory target.
func ResolveProvisionDirectory(vmDir string) (string, error) {
	clean := winProvisionPath(vmDir)
	resolved, err := filepath.EvalSymlinks(clean)
	// The Go path walk classifies an intermediate junction as a non-directory.
	if errors.Is(err, syscall.ENOTDIR) {
		resolved, err = clean, nil
	}
	if err != nil {
		return "", err
	}
	// Go's EvalSymlinks leaves junctions in the path. Query the target from an open handle.
	ptr, err := windows.UTF16PtrFromString(winProvisionPath(resolved))
	if err != nil {
		return "", err
	}
	h, err := windows.CreateFile(ptr, windows.FILE_READ_ATTRIBUTES, shareAllProvisionFile, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", &os.PathError{Op: "open", Path: resolved, Err: err}
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, windows.MAX_PATH)
	for {
		n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
		if err != nil {
			return "", &os.PathError{Op: "resolve", Path: resolved, Err: err}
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

func openProvisionDir(vmDir string, expected *ProvisionFileState) (windows.Handle, error) {
	resolved, err := ResolveProvisionDirectory(vmDir)
	var dir windows.Handle
	if err == nil {
		ptr, pathErr := windows.UTF16PtrFromString(winProvisionPath(resolved))
		if pathErr != nil {
			return 0, pathErr
		}
		dir, err = windows.CreateFile(ptr, windows.FILE_READ_ATTRIBUTES|windows.FILE_TRAVERSE,
			windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING,
			windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	}
	if errors.Is(err, os.ErrNotExist) {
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

const shareAllProvisionFile = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE

func provisionFileSize(vmDir, name string) int64 {
	dir, err := openProvisionDir(vmDir, nil)
	if err != nil || dir == 0 {
		return -1
	}
	defer windows.CloseHandle(dir)
	h, err := openProvisionFileAt(dir, name, windows.FILE_READ_ATTRIBUTES, shareAllProvisionFile, windows.FILE_OPEN)
	if err != nil {
		return -1
	}
	defer windows.CloseHandle(h)
	info, err := verifyExclusiveDiskFileHandle(h, name, nil)
	if err != nil {
		return -1
	}
	return int64(info.FileSizeHigh)<<32 | int64(info.FileSizeLow)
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

func secureRemoveProvisionImageOS(vmDir string, expected *provisionWipeState) (bool, error) {
	var directory, image *ProvisionFileState
	if expected != nil {
		directory, image = &expected.directory, &expected.image
	}
	dir, err := openProvisionDir(vmDir, directory)
	if err != nil || dir == 0 {
		return false, err
	}
	defer windows.CloseHandle(dir)

	path := ProvisionImagePath(vmDir)
	inspect := func(share uint32) (windows.Handle, error) {
		return openProvisionFileAt(dir, ProvisionImageFilename, windows.FILE_READ_ATTRIBUTES, share, windows.FILE_OPEN)
	}
	h, err := inspect(shareAllProvisionFile)
	if isWinNotExist(err) {
		if image != nil && image.Exists {
			return false, fmt.Errorf("%w: %s", errProvisionChanged, path)
		}
		return finishWinProvisionWipe(dir, path)
	}
	if err != nil {
		return false, err
	}
	info, err := verifyExclusiveDiskFileHandle(h, path, image)
	windows.CloseHandle(h)
	if err != nil {
		return false, err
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
		_, err = clearWinProvisionMarkers(dir, true)
		return errors.Join(wipeErr, err)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_READONLY != 0 {
		if err := clearWinReadOnlyIfExclusive(dir, path, identity); err != nil {
			if errors.Is(err, errProvisionUnsafeFile) || errors.Is(err, errProvisionChanged) {
				return false, err
			}
			return false, markPending(fmt.Errorf("clear read-only attribute on provisioning image: %w", err))
		}
	}
	h, err = openProvisionFileAt(dir, ProvisionImageFilename, windows.GENERIC_WRITE|windows.FILE_READ_ATTRIBUTES|windows.DELETE, 0, windows.FILE_OPEN)
	if err != nil {
		return false, markPending(fmt.Errorf("open provisioning image for secure wipe: %w", err))
	}
	info, err = verifyExclusiveDiskFileHandle(h, path, &identity)
	if err != nil {
		windows.CloseHandle(h)
		return false, err
	}
	f := os.NewFile(uintptr(h), path)
	size := int64(info.FileSizeHigh)<<32 | int64(info.FileSizeLow)
	wipeErr := zeroFillFile(f, size)
	if wipeErr == nil {
		wipeErr = deleteWinProvisionHandle(h)
	}
	if err := errors.Join(wipeErr, f.Close()); err != nil {
		return false, markPending(err)
	}
	_, err = finishWinProvisionWipe(dir, path)
	return err == nil, err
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

func finishWinProvisionWipe(dir windows.Handle, path string) (bool, error) {
	if beforeFinishProvisionWipe != nil {
		beforeFinishProvisionWipe()
	}
	unlock, err := lockWinProvisionState(dir)
	if err != nil {
		return false, err
	}
	defer unlock()
	h, err := openProvisionFileAt(dir, ProvisionImageFilename, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, windows.FILE_OPEN)
	if isWinNotExist(err) {
		return clearWinProvisionMarkers(dir, false)
	}
	if err != nil {
		return false, err
	}
	windows.CloseHandle(h)
	return false, fmt.Errorf("%w: %s was republished during secure wipe", errProvisionChanged, path)
}

func deleteWinProvisionHandle(h windows.Handle) error {
	deleteFile := byte(1)
	return windows.SetFileInformationByHandle(h, windows.FileDispositionInfo, &deleteFile, 1)
}

func clearWinProvisionMarkers(dir windows.Handle, pending bool) (bool, error) {
	staged, stagedErr := removeWinProvisionMarkerAt(dir, provisionStagedMarkerFilename)
	ready, readyErr := removeWinProvisionMarkerAt(dir, provisionReadyMarkerFilename)
	if pending {
		return staged || ready, errors.Join(stagedErr, readyErr, writeWinProvisionMarkerAt(dir, provisionWipePendingFilename))
	}
	wipe, wipeErr := removeWinProvisionMarkerAt(dir, provisionWipePendingFilename)
	return staged || ready || wipe, errors.Join(stagedErr, readyErr, wipeErr)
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

func removeWinProvisionMarkerAt(dir windows.Handle, name string) (bool, error) {
	h, err := openProvisionFileAt(dir, name, windows.DELETE|windows.FILE_READ_ATTRIBUTES, 0, windows.FILE_OPEN)
	if isWinNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer windows.CloseHandle(h)
	if _, err := verifyExclusiveDiskFileHandle(h, name, nil); err != nil {
		return false, err
	}
	err = deleteWinProvisionHandle(h)
	return err == nil, err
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
	_, err = removeWinProvisionMarkerAt(dir, name)
	return err
}
