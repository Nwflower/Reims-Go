package processid

import (
	"errors"

	"golang.org/x/sys/unix"
)

func creationTime(pid uint32) (int64, error) {
	info, err := unix.SysctlKinfoProc("kern.proc.pid", int(pid))
	if err != nil {
		// A short (zero-length) sysctl result can also mean the process exited.
		if pid <= 1<<31-1 && errors.Is(unix.Kill(int(pid), 0), unix.ESRCH) {
			return 0, nil
		}
		return 0, err
	}
	if info.Proc.P_stat == 5 { // SZOMB
		return 0, nil
	}
	return info.Proc.P_starttime.Nano() / 100, nil
}
