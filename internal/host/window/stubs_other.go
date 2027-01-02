//go:build !windows

package window

// FocusProcessTreeWindow is not implemented off Windows.
func FocusProcessTreeWindow([]uint32) bool { return false }

// FindProcessDisplayWindow is not implemented off Windows.
func FindProcessDisplayWindow([]uint32, DisplayWindowFilter) uintptr { return 0 }

// IsWindowBorderlessFullscreen is not implemented off Windows.
func IsWindowBorderlessFullscreen(uintptr) bool { return false }
