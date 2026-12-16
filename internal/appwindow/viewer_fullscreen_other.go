//go:build !linux

package appwindow

import "errors"

// ToggleViewerFullscreen is only meaningful where hosted VM windows are drawn
// by our own GTK viewer (Linux). Elsewhere hosted windows are owned by the
// host and callers use the host window API instead.
func ToggleViewerFullscreen(_ string) (fullscreen bool, found bool, err error) {
	return false, false, errors.New("viewer fullscreen is not supported on this platform")
}
