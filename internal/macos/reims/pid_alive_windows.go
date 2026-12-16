//go:build windows

package reims

import (
	"errors"

	"golang.org/x/sys/windows"
)

const winStillActive = 259

func isProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		// Mirror Unix EPERM semantics: if the PID exists in an elevated or
		// protected session we cannot query, conservatively treat it as alive.
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			return true
		}
		return false
	}
	defer func() { _ = windows.CloseHandle(h) }()
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return true
	}
	return code == winStillActive
}
