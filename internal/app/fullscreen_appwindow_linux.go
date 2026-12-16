//go:build linux

package app

import (
	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// toggleAppWindowFullscreen switches fullscreen on the main Wails window.
//
// On Linux the VM display is rendered inside the main window as a frontend
// canvas (QEMU runs with -display none and has no window of its own), so the
// correct window to make fullscreen is the application window itself.
// Returns (newFullscreenState, handled); handled is always true on Linux.
func (a *App) toggleAppWindowFullscreen() (bool, bool) {
	ctx := a.baseCtx()
	next := !wailsRuntime.WindowIsFullscreen(ctx)
	if next {
		wailsRuntime.WindowFullscreen(ctx)
	} else {
		wailsRuntime.WindowUnfullscreen(ctx)
	}
	return next, true
}
