//go:build !windows && !linux

package host

import "errors"

// IsProcessTreeWindowFullscreen is not implemented on this platform.
func IsProcessTreeWindowFullscreen([]uint32) bool { return false }

// ToggleProcessTreeWindowFullscreen is not implemented on this platform.
func ToggleProcessTreeWindowFullscreen([]uint32) (bool, error) {
	return false, errors.New("toggling a VM window's full screen mode is not supported on this platform")
}
