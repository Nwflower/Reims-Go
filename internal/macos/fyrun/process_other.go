//go:build !windows

package fyrun

import (
	"syscall"

	"github.com/Nwflower/reims-go/internal/host"
)

func isProcessAlive(pid int, createdAt int64) bool {
	if pid <= 0 {
		return false
	}
	if err := syscall.Kill(pid, 0); err != nil {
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
