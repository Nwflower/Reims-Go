//go:build windows

// SPDX-License-Identifier: GPL-2.0-or-later

package usb

import (
	"errors"
	"time"

	"golang.org/x/sys/windows"
)

// processStart returns when a process started, so that a later process that
// happens to have the same ID is not mistaken for it.
func processStart(pid int) (time.Time, bool) {
	if pid <= 0 {
		return time.Time{}, false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return time.Time{}, false
	}
	defer windows.CloseHandle(h)
	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &creation, &exit, &kernel, &user); err != nil {
		return time.Time{}, false
	}
	return time.Unix(0, creation.Nanoseconds()), true
}

// processAlive reports whether the process is still running and is the one that
// started at the time given.
func processAlive(pid int, start time.Time) bool {
	if pid <= 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	event, err := windows.WaitForSingleObject(h, 0)
	if err != nil || event != uint32(windows.WAIT_TIMEOUT) {
		return false
	}
	if start.IsZero() {
		return true
	}
	now, ok := processStart(pid)
	if !ok {
		return false
	}
	return now.Equal(start)
}

// processImage is the executable a process runs, or "".
func processImage(pid int) string {
	if pid <= 0 {
		return ""
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, windows.MAX_PATH)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil {
		return ""
	}
	return windows.UTF16ToString(buf[:size])
}

// isHelperProcess reports whether a process that wrote a journal is one of this
// program's elevated helpers, so that a journal of a helper that is still alive
// is not undone under it.
func isHelperProcess(pid int) bool {
	image := processImage(pid)
	if image == "" {
		return false
	}
	me := processImage(int(windows.GetCurrentProcessId()))
	if me == "" {
		return false
	}
	return equalFold(image, me)
}

var errNoProcess = errors.New("usb: no such process")
