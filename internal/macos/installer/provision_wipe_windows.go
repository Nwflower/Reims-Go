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

type winFileDispositionInfo struct {
	DeleteFile uint8
}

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

func validateProvisionDir(vmDir string) (bool, error) {
	ptr, err := winUTF16Path(vmDir)
	if err != nil {
		return false, err
	}
	h, err := windows.CreateFile(
		ptr,
		windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS,
		0,
	)
	if err != nil {
		if isWinNotExist(err) {
			return false, nil
		}
		return false, err
	}
	defer windows.CloseHandle(h)

	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return false, err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return false, fmt.Errorf("%w: VM directory %s is a symlink or reparse point", errProvisionUnsafeFile, vmDir)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return false, fmt.Errorf("%w: VM directory %s is not a directory", errProvisionUnsafeFile, vmDir)
	}
	return true, nil
}

func verifyExclusiveDiskFileHandle(h windows.Handle, path string) (int64, uint32, error) {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return 0, 0, fmt.Errorf("inspect provisioning file %s: %w", path, err)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return 0, 0, fmt.Errorf("%w: %s is a symlink or reparse point", errProvisionUnsafeFile, path)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		return 0, 0, fmt.Errorf("%w: %s is a directory", errProvisionUnsafeFile, path)
	}
	ft, err := windows.GetFileType(h)
	if err != nil || ft != windows.FILE_TYPE_DISK {
		return 0, 0, fmt.Errorf("%w: %s is not a regular disk file", errProvisionUnsafeFile, path)
	}
	if info.NumberOfLinks != 1 {
		return 0, 0, fmt.Errorf("%w: %s has %d hard links", errProvisionUnsafeFile, path, info.NumberOfLinks)
	}
	size := int64(info.FileSizeHigh)<<32 | int64(info.FileSizeLow)
	return size, info.FileAttributes, nil
}

func clearWinReadOnlyIfExclusive(ptr *uint16, path string) error {
	h, err := windows.CreateFile(
		ptr,
		windows.FILE_READ_ATTRIBUTES|windows.FILE_WRITE_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS,
		0,
	)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)

	_, attrs, err := verifyExclusiveDiskFileHandle(h, path)
	if err != nil {
		return err
	}
	if attrs&windows.FILE_ATTRIBUTE_READONLY == 0 {
		return nil
	}
	newAttrs := attrs &^ windows.FILE_ATTRIBUTE_READONLY
	if newAttrs == 0 {
		newAttrs = windows.FILE_ATTRIBUTE_NORMAL
	}
	basic := winFileBasicInfo{FileAttributes: newAttrs}
	return windows.SetFileInformationByHandle(
		h,
		windows.FileBasicInfo,
		(*byte)(unsafe.Pointer(&basic)),
		uint32(unsafe.Sizeof(basic)),
	)
}

func secureRemoveProvisionImageOS(vmDir string) error {
	exists, err := validateProvisionDir(vmDir)
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}

	p := ProvisionImagePath(vmDir)
	ptr, err := winUTF16Path(p)
	if err != nil {
		return err
	}

	inspectH, err := windows.CreateFile(
		ptr,
		windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS,
		0,
	)
	if err != nil {
		if isWinNotExist(err) {
			ClearProvisionStagedMarker(vmDir)
			ClearProvisionReadyMarker(vmDir)
			removeProvisionMarker(vmDir, provisionWipePendingFilename)
			return nil
		}
		return err
	}
	_, attrs, verifyErr := verifyExclusiveDiskFileHandle(inspectH, p)
	_ = windows.CloseHandle(inspectH)
	if verifyErr != nil {
		return verifyErr
	}

	if attrs&windows.FILE_ATTRIBUTE_READONLY != 0 {
		if err := clearWinReadOnlyIfExclusive(ptr, p); err != nil {
			if errors.Is(err, errProvisionUnsafeFile) {
				return err
			}
			ClearProvisionStagedMarker(vmDir)
			ClearProvisionReadyMarker(vmDir)
			writeProvisionMarker(vmDir, provisionWipePendingFilename)
			return fmt.Errorf("clear read-only attribute on provisioning image: %w", err)
		}
	}

	h, err := windows.CreateFile(
		ptr,
		windows.GENERIC_WRITE|windows.FILE_READ_ATTRIBUTES|windows.DELETE,
		0,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS,
		0,
	)
	if err != nil {
		if isWinNotExist(err) {
			ClearProvisionStagedMarker(vmDir)
			ClearProvisionReadyMarker(vmDir)
			removeProvisionMarker(vmDir, provisionWipePendingFilename)
			return nil
		}
		ClearProvisionStagedMarker(vmDir)
		ClearProvisionReadyMarker(vmDir)
		writeProvisionMarker(vmDir, provisionWipePendingFilename)
		return fmt.Errorf("open provisioning image for secure wipe: %w", err)
	}

	size, _, verifyErr := verifyExclusiveDiskFileHandle(h, p)
	if verifyErr != nil {
		_ = windows.CloseHandle(h)
		return verifyErr
	}

	f := os.NewFile(uintptr(h), p)
	if err := zeroFillFile(f, size); err != nil {
		_ = f.Close()
		ClearProvisionStagedMarker(vmDir)
		ClearProvisionReadyMarker(vmDir)
		writeProvisionMarker(vmDir, provisionWipePendingFilename)
		return err
	}

	disp := winFileDispositionInfo{DeleteFile: 1}
	delErr := windows.SetFileInformationByHandle(
		windows.Handle(f.Fd()),
		windows.FileDispositionInfo,
		&disp.DeleteFile,
		uint32(unsafe.Sizeof(disp)),
	)
	closeErr := f.Close()
	if delErr != nil {
		ClearProvisionStagedMarker(vmDir)
		ClearProvisionReadyMarker(vmDir)
		writeProvisionMarker(vmDir, provisionWipePendingFilename)
		return fmt.Errorf("remove provisioning image: %w", delErr)
	}
	if closeErr != nil {
		ClearProvisionStagedMarker(vmDir)
		ClearProvisionReadyMarker(vmDir)
		writeProvisionMarker(vmDir, provisionWipePendingFilename)
		return fmt.Errorf("close wiped provisioning image: %w", closeErr)
	}

	ClearProvisionStagedMarker(vmDir)
	ClearProvisionReadyMarker(vmDir)
	removeProvisionMarker(vmDir, provisionWipePendingFilename)
	return nil
}

func writeSafeProvisionMarker(vmDir, name string) error {
	exists, err := validateProvisionDir(vmDir)
	if err != nil || !exists {
		return err
	}
	p := filepath.Join(vmDir, name)
	ptr, err := winUTF16Path(p)
	if err != nil {
		return err
	}
	existing := false
	h, err := windows.CreateFile(
		ptr,
		windows.GENERIC_WRITE|windows.FILE_READ_ATTRIBUTES,
		0,
		nil,
		windows.CREATE_NEW,
		windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		if !errors.Is(err, windows.ERROR_FILE_EXISTS) {
			return err
		}
		existing = true
		h, err = windows.CreateFile(
			ptr,
			windows.GENERIC_WRITE|windows.FILE_READ_ATTRIBUTES,
			0,
			nil,
			windows.OPEN_EXISTING,
			windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS,
			0,
		)
		if err != nil {
			return err
		}
		if _, _, verifyErr := verifyExclusiveDiskFileHandle(h, p); verifyErr != nil {
			_ = windows.CloseHandle(h)
			return verifyErr
		}
	}
	f := os.NewFile(uintptr(h), p)
	if existing {
		if err := f.Truncate(0); err != nil {
			_ = f.Close()
			return err
		}
	}
	if _, err := f.Write([]byte("1\n")); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func removeSafeProvisionMarker(vmDir, name string) error {
	exists, err := validateProvisionDir(vmDir)
	if err != nil || !exists {
		return err
	}
	err = os.Remove(filepath.Join(vmDir, name))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
