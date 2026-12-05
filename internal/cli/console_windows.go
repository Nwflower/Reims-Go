//go:build windows

package cli

import (
	"os"
	"syscall"
)

var (
	kernel32          = syscall.NewLazyDLL("kernel32.dll")
	procAttachConsole = kernel32.NewProc("AttachConsole")
)

const attachParentProcess = ^uintptr(0) // ATTACH_PARENT_PROCESS, (DWORD)-1

// AttachConsole gives command-line mode somewhere to write. reims-go.exe is
// a GUI-subsystem program, so Windows starts it without a console. Handles
// the caller passed in (a pipe, a file: how agents and scripts run it) are
// kept; only missing ones are pointed at the console of the terminal that
// launched it.
func AttachConsole() {
	out, errOut, in := usable(os.Stdout), usable(os.Stderr), usable(os.Stdin)
	if out && errOut && in {
		return
	}
	if r, _, _ := procAttachConsole.Call(attachParentProcess); r == 0 {
		return // started from Explorer or a shortcut: nowhere to write
	}
	if !out || !errOut {
		if f, err := os.OpenFile("CONOUT$", os.O_RDWR, 0); err == nil {
			if !out {
				os.Stdout = f
			}
			if !errOut {
				os.Stderr = f
			}
		}
	}
	if !in {
		if f, err := os.OpenFile("CONIN$", os.O_RDWR, 0); err == nil {
			os.Stdin = f
		}
	}
}

// usable reports whether f wraps a real handle the caller passed in.
func usable(f *os.File) bool {
	if f == nil {
		return false
	}
	h := syscall.Handle(f.Fd())
	if h == 0 || h == syscall.InvalidHandle {
		return false
	}
	t, err := syscall.GetFileType(h)
	return err == nil && t != syscall.FILE_TYPE_UNKNOWN
}
