//go:build windows

package host

import (
	"encoding/binary"
	"errors"
	"fmt"
	"runtime"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	fileClipboardUser32      = windows.NewLazySystemDLL("user32.dll")
	fileClipboardKernel32    = windows.NewLazySystemDLL("kernel32.dll")
	procFileCreateWindow     = fileClipboardUser32.NewProc("CreateWindowExW")
	procFileDestroyWindow    = fileClipboardUser32.NewProc("DestroyWindow")
	procFileOpenClipboard    = fileClipboardUser32.NewProc("OpenClipboard")
	procFileCloseClipboard   = fileClipboardUser32.NewProc("CloseClipboard")
	procFileEmptyClipboard   = fileClipboardUser32.NewProc("EmptyClipboard")
	procFileSetClipboardData = fileClipboardUser32.NewProc("SetClipboardData")
	procFileGlobalAlloc      = fileClipboardKernel32.NewProc("GlobalAlloc")
	procFileGlobalFree       = fileClipboardKernel32.NewProc("GlobalFree")
	procFileGlobalLock       = fileClipboardKernel32.NewProc("GlobalLock")
	procFileGlobalUnlock     = fileClipboardKernel32.NewProc("GlobalUnlock")
	procFileMoveMemory       = fileClipboardKernel32.NewProc("RtlMoveMemory")
)

const (
	cfHDrop          = 15
	gmemMoveable     = 0x0002
	gmemZeroInit     = 0x0040
	hwndMessage      = ^uintptr(2)
	dropFilesHeadLen = 20
)

func CanCopyFileToClipboard() bool { return true }

// CopyFileToClipboard publishes an absolute file path in Windows file-drop format.
func CopyFileToClipboard(path string) (err error) {
	absPath, err := absoluteFilePath(path)
	if err != nil {
		return err
	}
	payload := buildDropFilesPayload([]string{absPath})

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	// EmptyClipboard needs a window owner for SetClipboardData to succeed.
	class := [...]uint16{'S', 'T', 'A', 'T', 'I', 'C', 0}
	hwnd, _, callErr := procFileCreateWindow.Call(0, uintptr(unsafe.Pointer(&class[0])), 0, 0,
		0, 0, 0, 0, hwndMessage, 0, 0, 0)
	if hwnd == 0 {
		return fmt.Errorf("CreateWindowExW: %w", callErr)
	}
	defer func() {
		if ok, _, destroyErr := procFileDestroyWindow.Call(hwnd); ok == 0 {
			err = errors.Join(err, fmt.Errorf("DestroyWindow: %w", destroyErr))
		}
	}()
	if err := openFileClipboard(hwnd); err != nil {
		return err
	}
	defer func() {
		if ok, _, closeErr := procFileCloseClipboard.Call(); ok == 0 {
			err = errors.Join(err, fmt.Errorf("CloseClipboard: %w", closeErr))
		}
	}()
	if ok, _, emptyErr := procFileEmptyClipboard.Call(); ok == 0 {
		return fmt.Errorf("EmptyClipboard: %w", emptyErr)
	}
	return setDropFilesData(payload)
}

func openFileClipboard(hwnd uintptr) error {
	for attempt := 1; ; attempt++ {
		ok, _, err := procFileOpenClipboard.Call(hwnd)
		if ok != 0 {
			return nil
		}
		if attempt == 5 {
			return fmt.Errorf("OpenClipboard: %w", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func setDropFilesData(payload []byte) (err error) {
	size := uintptr(len(payload))
	mem, _, callErr := procFileGlobalAlloc.Call(gmemMoveable|gmemZeroInit, size)
	if mem == 0 {
		return fmt.Errorf("GlobalAlloc: %w", callErr)
	}
	defer func() {
		if mem != 0 {
			if remaining, _, freeErr := procFileGlobalFree.Call(mem); remaining != 0 {
				err = errors.Join(err, fmt.Errorf("GlobalFree: %w", freeErr))
			}
		}
	}()
	ptr, _, callErr := procFileGlobalLock.Call(mem)
	if ptr == 0 {
		return fmt.Errorf("GlobalLock: %w", callErr)
	}
	procFileMoveMemory.Call(ptr, uintptr(unsafe.Pointer(&payload[0])), size)
	// A zero result with no last error means the final lock was released.
	if ok, _, unlockErr := procFileGlobalUnlock.Call(mem); ok == 0 && unlockErr != syscall.Errno(0) {
		return fmt.Errorf("GlobalUnlock: %w", unlockErr)
	}
	if ok, _, setErr := procFileSetClipboardData.Call(cfHDrop, mem); ok == 0 {
		return fmt.Errorf("SetClipboardData(CF_HDROP): %w", setErr)
	}
	mem = 0 // The system owns the handle after a successful transfer.
	return nil
}

func buildDropFilesPayload(paths []string) []byte {
	payload := make([]byte, dropFilesHeadLen)
	binary.LittleEndian.PutUint32(payload, dropFilesHeadLen)
	binary.LittleEndian.PutUint32(payload[16:], 1)
	for _, path := range paths {
		for _, word := range utf16.Encode([]rune(path)) {
			payload = binary.LittleEndian.AppendUint16(payload, word)
		}
		payload = append(payload, 0, 0)
	}
	if len(paths) == 0 {
		payload = append(payload, 0, 0)
	}
	return append(payload, 0, 0)
}
