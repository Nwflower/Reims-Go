//go:build darwin

package window

import "golang.org/x/sys/unix"

// ProcessCreateTime returns the macOS process start timestamp in 100ns ticks.
func ProcessCreateTime(pid uint32) (int64, bool) {
	if pid == 0 {
		return 0, false
	}
	info, err := unix.SysctlKinfoProc("kern.proc.pid", int(pid))
	if err != nil || info == nil || info.Proc.P_pid != int32(pid) {
		return 0, false
	}
	ct := info.Proc.P_starttime.Nano() / 100
	return ct, ct > 0
}
