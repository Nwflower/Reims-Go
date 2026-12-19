//go:build windows

package host

import (
	"fmt"
	"os"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	dialogNull      = 0x0000      // WM_NULL
	dialogActivate  = 0x0006      // WM_ACTIVATE
	dialogSetFocus  = 0x0007      // WM_SETFOCUS
	dialogKillFocus = 0x0008      // WM_KILLFOCUS
	dialogEnable    = 0x000a      // WM_ENABLE
	dialogWndProc   = ^uintptr(3) // GWLP_WNDPROC
)

var (
	findDialogOwner = user32.NewProc("FindWindowExW")
	dialogEnabled   = user32.NewProc("IsWindowEnabled")
	dialogFocus     = user32.NewProc("GetFocus")
	dialogPost      = user32.NewProc("PostMessageW")
	setDialogProc   = user32.NewProc("SetWindowLongPtrW")
	callDialogProc  = user32.NewProc("CallWindowProcW")
	guardMainWindow = sync.OnceValue(func() error {
		return guardDialogWindow("wailsWindow")
	})
)

// GuardDialogFocus protects the single Wails window for its lifetime.
// OnStartup runs after window creation, possibly on a different thread.
func GuardDialogFocus() error { return guardMainWindow() }

func guardDialogWindow(className string) error {
	class := windows.StringToUTF16Ptr(className)
	var hwnd uintptr
	for {
		hwnd, _, _ = findDialogOwner.Call(0, hwnd, uintptr(unsafe.Pointer(class)), 0)
		if hwnd == 0 {
			return fmt.Errorf("dialog focus: no %s window in current process", className)
		}
		if windowPID(hwnd) == uint32(os.Getpid()) {
			return installDialogFocusGuard(hwnd, dialogFocusOwners)
		}
	}
}

func dialogFocusOwners() (focus, foreground uintptr) {
	focus, _, _ = dialogFocus.Call()
	foreground, _, _ = procGetForegroundWindow.Call()
	return
}

func installDialogFocusGuard(hwnd uintptr, owners func() (uintptr, uintptr)) error {
	setProc := setDialogProc
	if unsafe.Sizeof(hwnd) == 4 {
		setProc = user32.NewProc("SetWindowLongW")
	}
	// A message can arrive on the UI thread before the startup goroutine
	// has saved the return value. Publish the previous procedure first.
	var previous uintptr
	ready := make(chan struct{})
	var pending bool // only accessed by the window thread
	callback := syscall.NewCallback(func(h, msg, wp, lp uintptr) uintptr {
		<-ready
		switch msg {
		case dialogSetFocus:
			// A modal picker can return focus before enabling its owner.
			// Wails v2 calls MoveFocus here and exits if WebView2 rejects it.
			enabled, _, _ := dialogEnabled.Call(h)
			pending = enabled == 0
			if pending {
				return 0
			}
		case dialogKillFocus:
			pending = false
		case dialogActivate:
			if uint16(wp) == 0 { // WA_INACTIVE
				pending = false
			}
		case dialogEnable:
			if wp == 0 {
				pending = false // a new modal cycle supersedes the last one
			}
		}
		result, _, _ := callDialogProc.Call(previous, h, msg, wp, lp)
		if !pending {
			return result
		}
		if msg != dialogEnable && msg != dialogActivate && msg != dialogNull {
			return result
		}
		if enabled, _, _ := dialogEnabled.Call(h); enabled == 0 {
			return result
		}
		focus, foreground := owners()
		switch {
		case focus != h:
			pending = false
		case foreground == h:
			pending = false // the original procedure can re-enter this callback
			callDialogProc.Call(previous, h, dialogSetFocus, 0, 0)
		case msg != dialogNull:
			// Foreground ownership may lag both messages. Recheck once after
			// dispatch unwinds, without polling or forcibly activating the owner.
			dialogPost.Call(h, dialogNull, 0, 0)
		}
		return result
	})
	var err error
	previous, _, err = setProc.Call(hwnd, dialogWndProc, callback)
	close(ready)
	if previous == 0 {
		return fmt.Errorf("install dialog focus guard: %w", err)
	}
	return nil
}
