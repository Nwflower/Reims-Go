//go:build darwin

package prociso

import (
	"fmt"
	"net"

	"golang.org/x/sys/unix"
)

// unixPeerIdentity reads kernel-authenticated LOCAL_PEERCRED and LOCAL_PEERPID
// credentials from the connected macOS AF_UNIX socket.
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
		cred    *unix.Xucred
		pid     int
		sockErr error
	)
	if err := raw.Control(func(fd uintptr) {
		cred, sockErr = unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
		if sockErr != nil {
			return
		}
		pid, sockErr = unix.GetsockoptInt(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERPID)
	}); err != nil {
		return PeerIdentity{}, err
	}
	if sockErr != nil {
		return PeerIdentity{}, fmt.Errorf("LOCAL_PEERCRED/LOCAL_PEERPID: %w", sockErr)
	}
	if cred == nil || pid <= 0 {
		return PeerIdentity{}, fmt.Errorf("LOCAL_PEERPID returned invalid pid")
	}
	return PeerIdentity{
		PID:     uint32(pid),
		UserSID: fmt.Sprintf("uid:%d", cred.Uid),
	}, nil
}
