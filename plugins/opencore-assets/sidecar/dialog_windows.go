//go:build windows

package main

import (
	"errors"
	"syscall"
	"unsafe"
)

const (
	ofnReadOnly      = 0x00000001
	ofnNoChangeDir   = 0x00000008
	ofnPathMustExist = 0x00000800
	ofnFileMustExist = 0x00001000
	ofnExplorer      = 0x00080000
)

var (
	comdlg32                 = syscall.NewLazyDLL("comdlg32.dll")
	procGetOpenFileNameW     = comdlg32.NewProc("GetOpenFileNameW")
	procCommDlgExtendedError = comdlg32.NewProc("CommDlgExtendedError")
)

// openFileNameW mirrors the OPENFILENAMEW layout of the Windows API.
type openFileNameW struct {
	structSize      uint32
	owner           uintptr
	instance        uintptr
	filter          *uint16
	customFilter    *uint16
	maxCustomFilter uint32
	filterIndex     uint32
	file            *uint16
	maxFile         uint32
	fileTitle       *uint16
	maxFileTitle    uint32
	initialDir      *uint16
	title           *uint16
	flags           uint32
	fileOffset      uint16
	fileExtension   uint16
	defExt          *uint16
	customData      uintptr
	hook            uintptr
	templateName    *uint16
	reserved        unsafe.Pointer
	reservedUint    uint32
	flagsEx         uint32
}

// pickZipFile shows the native Windows open dialog and returns the chosen path,
// or "" when the user cancels.
func pickZipFile(title string) (string, error) {
	titlePtr, err := syscall.UTF16PtrFromString(title)
	if err != nil {
		return "", err
	}
	// Double-NUL terminated filter: label \0 pattern \0 ... \0
	filter := make([]uint16, 0, 128)
	for _, part := range []string{
		"OpenCore 资源包 (*.zip)",
		"*.zip",
		"所有文件 (*.*)",
		"*.*",
	} {
		u, err := syscall.UTF16FromString(part)
		if err != nil {
			return "", err
		}
		filter = append(filter, u...)
	}
	filter = append(filter, 0)

	buf := make([]uint16, syscall.MAX_PATH*4)
	ofn := openFileNameW{
		owner:     0,
		filter:    &filter[0],
		file:      &buf[0],
		maxFile:   uint32(len(buf)),
		title:     titlePtr,
		flags:     ofnExplorer | ofnFileMustExist | ofnPathMustExist | ofnNoChangeDir | ofnReadOnly,
		fileTitle: nil,
	}
	ofn.structSize = uint32(unsafe.Sizeof(ofn))

	ret, _, callErr := procGetOpenFileNameW.Call(uintptr(unsafe.Pointer(&ofn)))
	if ret == 0 {
		// The dialog reports cancellation through CommDlgExtendedError; a zero
		// error means the user cancelled, anything else is a real failure.
		extended, _, _ := procCommDlgExtendedError.Call()
		if extended != 0 {
			return "", errors.New("打开文件对话框失败: " + callErr.Error())
		}
		return "", nil
	}
	return syscall.UTF16ToString(buf), nil
}
