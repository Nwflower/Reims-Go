//go:build !linux

package app

// focusAppWindow is only used on Linux, where the VM display lives inside the
// application window. Elsewhere the host window API locates the VM window.
func (a *App) focusAppWindow() bool {
	return false
}
