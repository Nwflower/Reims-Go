//go:build linux

package control

import (
	"net"

	"golang.org/x/sys/unix"
)

func unixPeerUID(conn net.Conn) uint32 {
	unixConn, ok := conn.(*net.UnixConn)
	if !ok {
		return ^uint32(0)
	}
	raw, err := unixConn.SyscallConn()
	if err != nil {
		return ^uint32(0)
	}
	var cred *unix.Ucred
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil || credErr != nil || cred == nil {
		return ^uint32(0)
	}
	return cred.Uid
}
