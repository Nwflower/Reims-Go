//go:build linux

package prociso

import (
	"fmt"
	"syscall"
)

func unixPeerCred(fd int) (uint32, uint32, error) {
	ucred, err := syscall.GetsockoptUcred(fd, syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	if err != nil {
		return 0, 0, fmt.Errorf("SO_PEERCRED: %w", err)
	}
	if ucred == nil || ucred.Pid <= 0 {
		return 0, 0, fmt.Errorf("SO_PEERCRED returned invalid pid")
	}
	return uint32(ucred.Pid), ucred.Uid, nil
}
