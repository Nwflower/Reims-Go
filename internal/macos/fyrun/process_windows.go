//go:build windows

package fyrun

import (
	"github.com/Nwflower/reims-go/internal/host"
	"golang.org/x/sys/windows"
)

func isProcessAlive(pid int, createdAt int64) bool {
	if pid <= 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil || code != 259 { // STILL_ACTIVE
		return false
	}
	if createdAt > 0 {
		actual, ok := host.ProcessCreateTime(uint32(pid))
		if ok && actual != createdAt {
			return false
		}
	}
	return true
}
