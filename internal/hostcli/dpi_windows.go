//go:build windows

package hostcli

import (
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32      = windows.NewLazySystemDLL("user32.dll")
	findWindow  = user32.NewProc("FindWindowExW")
	windowOwner = user32.NewProc("GetWindowThreadProcessId")
	sendTimeout = user32.NewProc("SendMessageTimeoutW")
)

// Send WM_NULL directly to the card thread, including when the card is
// hidden. Do not take the renderer lock or post into the business queue.
func overlayResponsive() bool {
	title, _ := windows.UTF16PtrFromString("Reims Native Mode")
	var hwnd uintptr
	for {
		hwnd, _, _ = findWindow.Call(0, hwnd, 0, uintptr(unsafe.Pointer(title)))
		if hwnd == 0 {
			return false
		}
		var pid uint32
		windowOwner.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
		if pid != uint32(os.Getpid()) {
			continue
		}
		const abortIfHung = 2
		ok, _, _ := sendTimeout.Call(hwnd, 0, 0, 0, abortIfHung, 500, 0)
		return ok != 0
	}
}

// enablePerMonitorV2DPI enables Per-Monitor V2 DPI awareness on Windows so
// full-screen software overlays never suffer 150%/200% DWM virtualization
// (verified in Spike S1).
func enablePerMonitorV2DPI() {
	proc := user32.NewProc("SetProcessDpiAwarenessContext")
	if proc.Find() != nil {
		return
	}
	// DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 = (DPI_AWARENESS_CONTEXT)-4
	const perMonitorAwareV2 = ^uintptr(3)
	_, _, _ = proc.Call(perMonitorAwareV2)
}
