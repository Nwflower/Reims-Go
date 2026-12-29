//go:build windows

package budget

import (
	"fmt"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	processMemoryPriorityClass        = 0
	memoryPriorityNormal       uint32 = 5
	fileAttrNotContentIndexed         = 0x00002000
	fileAttrReparsePoint              = 0x00000400
)

var procSetProcessInformation = kernel32MemDLL.NewProc("SetProcessInformation")

type memoryPriorityInformation struct {
	MemoryPriority uint32
}

// SetProcessMemoryPriorityNormal sets ProcessMemoryPriority = 5 (MEMORY_PRIORITY_NORMAL)
// on pid as a best-effort safeguard against background page demotion. This does
// not lock pages in RAM.
func SetProcessMemoryPriorityNormal(pid uint32) error {
	if pid == 0 {
		return fmt.Errorf("invalid pid 0")
	}
	if err := procSetProcessInformation.Find(); err != nil {
		return err
	}
	h, err := windows.OpenProcess(windows.PROCESS_SET_INFORMATION, false, pid)
	if err != nil {
		return fmt.Errorf("OpenProcess(%d): %w", pid, err)
	}
	defer windows.CloseHandle(h)

	info := memoryPriorityInformation{MemoryPriority: memoryPriorityNormal}
	r, _, callErr := procSetProcessInformation.Call(
		uintptr(h),
		uintptr(processMemoryPriorityClass),
		uintptr(unsafe.Pointer(&info)),
		uintptr(unsafe.Sizeof(info)),
	)
	if r == 0 {
		return fmt.Errorf("SetProcessInformation(ProcessMemoryPriority, %d): %w", pid, callErr)
	}
	return nil
}

func readCheckedVMDirAttrs(allowedRoot, dir string) (*uint16, uint32, error) {
	realDir, err := validateOwnedVMDir(allowedRoot, dir)
	if err != nil {
		return nil, 0, err
	}
	ptr, err := syscall.UTF16PtrFromString(realDir)
	if err != nil {
		return nil, 0, err
	}
	attrs, err := windows.GetFileAttributes(ptr)
	if err != nil {
		return nil, 0, fmt.Errorf("GetFileAttributes(%s): %w", realDir, err)
	}
	if attrs&windows.FILE_ATTRIBUTE_DIRECTORY == 0 || attrs&fileAttrReparsePoint != 0 {
		return nil, 0, fmt.Errorf("%s is not a plain non-reparse directory", realDir)
	}
	return ptr, attrs, nil
}

// ReadDirNotContentIndexed validates dir under allowedRoot and reports whether
// FILE_ATTRIBUTE_NOT_CONTENT_INDEXED is currently set.
func ReadDirNotContentIndexed(allowedRoot, dir string) (bool, error) {
	_, attrs, err := readCheckedVMDirAttrs(allowedRoot, dir)
	if err != nil {
		return false, err
	}
	return (attrs & fileAttrNotContentIndexed) != 0, nil
}

// ApplyDirNotContentIndexed sets FILE_ATTRIBUTE_NOT_CONTENT_INDEXED on a
// controlled VM-owned subdirectory inside allowedRoot and reports whether the
// attribute was already present so RestoreDirNotContentIndexed can idempotently
// restore the prior value.
func ApplyDirNotContentIndexed(allowedRoot, dir string) (hadNotIndexed bool, err error) {
	ptr, attrs, err := readCheckedVMDirAttrs(allowedRoot, dir)
	if err != nil {
		return false, err
	}
	hadNotIndexed = (attrs & fileAttrNotContentIndexed) != 0
	if hadNotIndexed {
		return true, nil
	}
	if err := windows.SetFileAttributes(ptr, attrs|fileAttrNotContentIndexed); err != nil {
		return false, fmt.Errorf("SetFileAttributes(%s): %w", dir, err)
	}
	return false, nil
}

// RestoreDirNotContentIndexed idempotently restores FILE_ATTRIBUTE_NOT_CONTENT_INDEXED
// on a validated VM-owned directory inside allowedRoot to match hadNotIndexed.
func RestoreDirNotContentIndexed(allowedRoot, dir string, hadNotIndexed bool) error {
	ptr, attrs, err := readCheckedVMDirAttrs(allowedRoot, dir)
	if err != nil {
		return err
	}
	currentlySet := (attrs & fileAttrNotContentIndexed) != 0
	if currentlySet == hadNotIndexed {
		return nil
	}
	next := attrs &^ fileAttrNotContentIndexed
	if hadNotIndexed {
		next = attrs | fileAttrNotContentIndexed
	}
	if err := windows.SetFileAttributes(ptr, next); err != nil {
		return fmt.Errorf("SetFileAttributes(%s): %w", dir, err)
	}
	return nil
}
