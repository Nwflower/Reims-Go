//go:build !linux

package qemuadapter

import (
	"fmt"
	"net"
	"path/filepath"
)

func verifyDefaultQMPPeer(nc net.Conn, network, expectedAddr string, expectedPID uint32) error {
	if nc == nil {
		return fmt.Errorf("nil QMP connection")
	}
	if expectedPID == 0 {
		return fmt.Errorf("cannot bind QMP peer without launched QEMU PID")
	}
	if nc.RemoteAddr() == nil {
		return fmt.Errorf("missing QMP remote address")
	}
	gotAddr := nc.RemoteAddr().String()
	switch network {
	case "tcp":
		if gotAddr != expectedAddr {
			return fmt.Errorf("QMP remote addr=%q != expected %q", gotAddr, expectedAddr)
		}
	case "unix":
		if filepath.Clean(gotAddr) != filepath.Clean(expectedAddr) {
			return fmt.Errorf("QMP unix peer addr=%q != expected %q", gotAddr, expectedAddr)
		}
	}
	return nil
}
