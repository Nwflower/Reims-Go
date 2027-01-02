package vmuse

import (
	"github.com/Nwflower/reims-go/internal/corectl/processid"
	"golang.org/x/sys/unix"
)

func processIdentity(pid uint32) (processid.Identity, error) {
	info, err := unix.SysctlKinfoProc("kern.proc.pid", int(pid))
	if err != nil {
		return processid.Identity{}, err
	}
	return processid.Identity{PID: pid, CreateTime100ns: info.Proc.P_starttime.Nano() / 100}, nil
}
