//go:build linux

package app

// focusAppWindow brings the main application window to the foreground.
//
// On Linux the VM display is rendered inside the main window (QEMU runs with
// -display none and has no X11 window of its own), so focusing the Wails window
// is what "locate/show the VM window" means. Returns true when handled.
func (a *App) focusAppWindow() bool {
	if a.ctx == nil {
		return false
	}
	a.showMainWindow()
	return true
}
