//go:build windows

package main

import "syscall"

// enablePerMonitorV2DPI enables Per-Monitor V2 DPI awareness on Windows so
// full-screen software overlays never suffer 150%/200% DWM virtualization
// (verified in Spike S1).
func enablePerMonitorV2DPI() {
	user32 := syscall.NewLazyDLL("user32.dll")
	proc := user32.NewProc("SetProcessDpiAwarenessContext")
	if proc.Find() != nil {
		return
	}
	// DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 = (DPI_AWARENESS_CONTEXT)-4
	const perMonitorAwareV2 = ^uintptr(3)
	_, _, _ = proc.Call(perMonitorAwareV2)
}
