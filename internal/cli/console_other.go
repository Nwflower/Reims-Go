//go:build !windows

package cli

// AttachConsole is only needed for Windows GUI-subsystem builds.
func AttachConsole() {}
