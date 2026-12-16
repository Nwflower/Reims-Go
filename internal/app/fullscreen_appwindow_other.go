//go:build !linux

package app

// toggleAppWindowFullscreen is only used on Linux, where the VM display is
// rendered inside the application window. On other platforms hosted VM display
// windows are owned by the host and handled by host.ToggleProcessTreeWindowFullscreen.
func (a *App) toggleAppWindowFullscreen() (bool, bool) {
	return false, false
}
