//go:build !windows

package usbredir

import "net"

// VerifyLoopbackPeerPID fails closed on non-Windows hosts where loopback TCP
// peer-PID lookup is not implemented. Unix hosts should use Unix domain sockets
// or provide an explicit PeerVerifier.
func VerifyLoopbackPeerPID(_ net.Conn, expectedPID int) error {
	if expectedPID <= 0 {
		return ErrInvalidPeerPID
	}
	return ErrPeerVerificationUnsupported
}
