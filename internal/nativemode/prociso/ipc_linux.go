//go:build linux

package prociso

import (
	"fmt"
	"net"
	"syscall"
)

// unixPeerIdentity reads kernel-authenticated SO_PEERCRED credentials from the
// connected Linux AF_UNIX socket.
func unixPeerIdentity(conn net.Conn) (PeerIdentity, error) {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return PeerIdentity{}, fmt.Errorf("unexpected connection type %T", conn)
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return PeerIdentity{}, err
	}
	var (
		ucred   *syscall.Ucred
		sockErr error
	)
	if err := raw.Control(func(fd uintptr) {
		ucred, sockErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return PeerIdentity{}, err
	}
	if sockErr != nil {
		return PeerIdentity{}, fmt.Errorf("SO_PEERCRED: %w", sockErr)
	}
	if ucred == nil || ucred.Pid <= 0 {
		return PeerIdentity{}, fmt.Errorf("SO_PEERCRED returned invalid pid")
	}
	return PeerIdentity{
		PID:     uint32(ucred.Pid),
		UserSID: fmt.Sprintf("uid:%d", ucred.Uid),
	}, nil
}
