//go:build windows

package packetbridge

import (
	"context"
	"net"

	"github.com/Microsoft/go-winio"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/networkmsg"
	"golang.org/x/sys/windows"
)

func authorizePeer(ctx context.Context, conn net.Conn, cfg Config) error {
	if cfg.FyRunPath == "" {
		return AuthorizeQEMUPeer(ctx, conn, cfg.VMDir, cfg.QEMUPath)
	}
	pipe, ok := conn.(interface {
		winio.PipeConn
		Fd() uintptr
	})
	if !ok || cfg.VMDir == "" || cfg.QEMUPath != "" {
		return networkmsg.Error("packet_peer", nil)
	}
	var pid uint32
	err := windows.GetNamedPipeClientProcessId(windows.Handle(pipe.Fd()), &pid)
	return cfg.verifyProcess(ctx, pid, err)
}

func verifyUnixPeer(ctx context.Context, uc *net.UnixConn, cfg Config) error {
	pid, err := host.UnixPeerPID(uc)
	return cfg.verifyProcess(ctx, pid, err)
}

func (cfg Config) verifyProcess(ctx context.Context, pid uint32, err error) error {
	if err != nil || pid == 0 {
		return networkmsg.Error("packet_peer", err)
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, pid)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	var path [32768]uint16
	size := uint32(len(path))
	if err := windows.QueryFullProcessImageName(h, 0, &path[0], &size); err != nil {
		return err
	}
	if err := cfg.verifyImage(windows.UTF16ToString(path[:size])); err != nil {
		return err
	}
	peer := peerIdentity{pid: pid}
	if cfg.FyRunPath != "" {
		// Match host.ProcessCreateTime's raw FILETIME using the same handle
		// that supplied the image name and remains pinned until publication.
		var created, exit, kernel, user windows.Filetime
		if err := windows.GetProcessTimes(h, &created, &exit, &kernel, &user); err != nil {
			return networkmsg.Error("packet_peer", err)
		}
		peer.created = int64(created.HighDateTime)<<32 | int64(created.LowDateTime)
	}
	return peer.waitRegistered(ctx, cfg, func() bool {
		state, err := windows.WaitForSingleObject(h, 0)
		return err == nil && state == uint32(windows.WAIT_TIMEOUT)
	})
}
