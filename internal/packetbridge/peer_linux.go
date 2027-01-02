package packetbridge

import (
	"context"
	"fmt"
	"net"
	"os"

	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/networkmsg"
	"golang.org/x/sys/unix"
)

func authorizePeer(ctx context.Context, conn net.Conn, cfg Config) error {
	return authorizeUnix(ctx, conn, cfg)
}

func verifyUnixPeer(ctx context.Context, conn *net.UnixConn, cfg Config) error {
	if cfg.FyRunPath == "" {
		return Available()
	}
	raw, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	var cred *unix.Ucred
	if controlErr := raw.Control(func(fd uintptr) {
		cred, err = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); controlErr != nil {
		return controlErr
	}
	if err != nil || cred.Pid <= 0 || cred.Uid != uint32(os.Geteuid()) {
		return networkmsg.Error("packet_peer", err)
	}
	pid := uint32(cred.Pid)
	created, ok := host.ProcessCreateTime(pid)
	if !ok {
		return networkmsg.Error("packet_peer", nil)
	}
	image := fmt.Sprintf("/proc/%d/exe", pid)
	peer := peerIdentity{pid: pid, created: created}
	return peer.waitRegistered(ctx, cfg, func() bool {
		now, ok := host.ProcessCreateTime(pid)
		return ok && now == created && cfg.verifyImage(image) == nil
	})
}
