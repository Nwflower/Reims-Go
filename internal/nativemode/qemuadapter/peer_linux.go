//go:build linux

package qemuadapter

import (
	"fmt"
	"net"
	"os"
	"syscall"
)

func verifyDefaultQMPPeer(nc net.Conn, network, expectedAddr string, expectedPID uint32) error {
	if network == "unix" {
		uc, ok := nc.(*net.UnixConn)
		if !ok {
			return fmt.Errorf("expected UnixConn for QMP peer verification, got %T", nc)
		}
		raw, err := uc.SyscallConn()
		if err != nil {
			return err
		}
		var ucred *syscall.Ucred
		var ctrlErr error
		if err := raw.Control(func(fd uintptr) {
			ucred, ctrlErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
		}); err != nil {
			return err
		}
		if ctrlErr != nil {
			return ctrlErr
		}
		if ucred == nil {
			return fmt.Errorf("missing SO_PEERCRED for QMP unix peer")
		}
		if int(ucred.Uid) != os.Getuid() {
			return fmt.Errorf("QMP peer uid=%d != current uid=%d", ucred.Uid, os.Getuid())
		}
		if expectedPID > 0 && uint32(ucred.Pid) != expectedPID {
			return fmt.Errorf("QMP peer pid=%d != expected QEMU pid=%d", ucred.Pid, expectedPID)
		}
		return nil
	}
	if nc.RemoteAddr() == nil || nc.RemoteAddr().String() != expectedAddr {
		return fmt.Errorf("QMP remote addr=%v != expected %q", nc.RemoteAddr(), expectedAddr)
	}
	return nil
}
