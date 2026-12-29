//go:build windows

package reimsos

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32ReimsOS                 = windows.NewLazySystemDLL("kernel32.dll")
	procGetVolumePathNameW          = kernel32ReimsOS.NewProc("GetVolumePathNameW")
	procGetVolumeNameForVolMountPtW = kernel32ReimsOS.NewProc("GetVolumeNameForVolumeMountPointW")
)

// ResolveVolumeGUID strictly resolves all symlinks/reparse points on path
// (failing closed if resolution fails!) and returns the canonical Windows
// Volume GUID (`\\?\volume{...}\`) hosting the underlying target file.
func ResolveVolumeGUID(path string) (string, error) {
	cleaned := filepath.Clean(strings.TrimSpace(path))
	if cleaned == "" || cleaned == "." {
		return "", fmt.Errorf("empty path for volume GUID lookup")
	}
	realPath, err := filepath.EvalSymlinks(cleaned)
	if err != nil {
		return "", fmt.Errorf("resolve symlinks/reparse points for %s: %w", cleaned, err)
	}
	abs, err := filepath.Abs(realPath)
	if err != nil {
		return "", fmt.Errorf("abs(%s): %w", realPath, err)
	}
	inPtr, err := syscall.UTF16PtrFromString(abs)
	if err != nil {
		return "", err
	}
	mountBuf := make([]uint16, windows.MAX_PATH+64)
	r, _, callErr := procGetVolumePathNameW.Call(
		uintptr(unsafe.Pointer(inPtr)),
		uintptr(unsafe.Pointer(&mountBuf[0])),
		uintptr(len(mountBuf)),
	)
	if r == 0 {
		return "", fmt.Errorf("GetVolumePathNameW(%s): %w", abs, callErr)
	}
	volBuf := make([]uint16, 128)
	r2, _, callErr2 := procGetVolumeNameForVolMountPtW.Call(
		uintptr(unsafe.Pointer(&mountBuf[0])),
		uintptr(unsafe.Pointer(&volBuf[0])),
		uintptr(len(volBuf)),
	)
	if r2 == 0 {
		return "", fmt.Errorf("GetVolumeNameForVolumeMountPointW(%s): %w", syscall.UTF16ToString(mountBuf), callErr2)
	}
	return strings.ToLower(strings.TrimSpace(syscall.UTF16ToString(volBuf))), nil
}

// SystemDriveVolumeGUID returns the Windows Volume GUID of `%SystemDrive%\`.
func SystemDriveVolumeGUID() (string, error) {
	sysDrive := strings.TrimSpace(os.Getenv("SystemDrive"))
	if sysDrive == "" {
		sysDrive = "C:"
	}
	if !strings.HasSuffix(sysDrive, `\`) {
		sysDrive += `\`
	}
	return ResolveVolumeGUID(sysDrive)
}
