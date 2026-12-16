//go:build !windows && !linux

package host

// FocusProcessTreeWindow is not implemented on this platform.
func FocusProcessTreeWindow([]uint32) bool { return false }
