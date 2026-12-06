package runtime

import (
	"os"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

func wire2Redirect(info os.FileInfo) bool {
	data, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return !ok || data.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0
}

func wire2ChangeTime(f *os.File) int64 {
	// FILE_BASIC_INFO includes the NTFS change time, which os.FileInfo does
	// not expose. Zero indicates that the filesystem cannot supply it.
	var info struct {
		Creation, Access, Write, Change int64
		Attributes                      uint32
		_                               uint32
	}
	if err := windows.GetFileInformationByHandleEx(windows.Handle(f.Fd()), windows.FileBasicInfo,
		(*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		return 0
	}
	return info.Change
}
