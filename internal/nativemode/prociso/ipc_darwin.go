//go:build darwin

package prociso

import (
	"fmt"

	"golang.org/x/sys/unix"
)

func unixPeerCred(fd int) (uint32, uint32, error) {
	cred, err := unix.GetsockoptXucred(fd, unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	if err != nil {
		return 0, 0, fmt.Errorf("LOCAL_PEERCRED: %w", err)
	}
	pid, err := unix.GetsockoptInt(fd, unix.SOL_LOCAL, unix.LOCAL_PEERPID)
	if err != nil {
		return 0, 0, fmt.Errorf("LOCAL_PEERPID: %w", err)
	}
	if cred == nil || pid <= 0 {
		return 0, 0, fmt.Errorf("LOCAL_PEERPID returned invalid pid")
	}
	return uint32(pid), cred.Uid, nil
}
