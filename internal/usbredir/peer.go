package usbredir

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

var (
	// ErrInvalidPeerPID is returned when a caller omits or supplies a non-positive
	// expected QEMU PID for loopback peer authentication.
	ErrInvalidPeerPID = errors.New("usbredir: expected QEMU PID must be positive")
	// ErrPeerPIDMismatch is returned when an incoming loopback TCP connection is
	// owned by a process other than the target VM's QEMU PID.
	ErrPeerPIDMismatch = errors.New("usbredir: loopback peer PID mismatch")
	// ErrPeerNotFound is returned when the OS TCP table does not contain an
	// active entry matching the accepted loopback connection.
	ErrPeerNotFound = errors.New("usbredir: loopback peer connection not found in OS socket table")
	// ErrPeerVerificationUnsupported is returned on platforms where loopback TCP
	// peer-PID verification is not implemented.
	ErrPeerVerificationUnsupported = errors.New("usbredir: loopback TCP peer verification unsupported on this platform")
)

// PeerVerifier validates that an accepted connection originates from the target
// VM's QEMU process (expectedPID). Returning a non-nil error causes the
// connection to be rejected and closed before any USB redirection traffic runs.
type PeerVerifier func(conn net.Conn, expectedPID int) error

// ReadQEMUPID reads and validates the target VM's qemu.pid file inside vmDir.
func ReadQEMUPID(vmDir string) (int, error) {
	if strings.TrimSpace(vmDir) == "" {
		return 0, fmt.Errorf("read qemu.pid: empty VM directory")
	}
	raw, err := os.ReadFile(filepath.Join(vmDir, "qemu.pid"))
	if err != nil {
		return 0, fmt.Errorf("read qemu.pid: %w", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		return 0, fmt.Errorf("invalid qemu.pid content %q", strings.TrimSpace(string(raw)))
	}
	return pid, nil
}

// AcceptVerifiedPeer accepts connections on ln until one passes verify against
// expectedPID or ctx is canceled. Any unauthorized connection is closed
// immediately without closing ln or exposing session state. Once the verified
// QEMU peer is accepted, ln is closed immediately (single-accept).
func AcceptVerifiedPeer(
	ctx context.Context,
	ln net.Listener,
	expectedPID int,
	verify PeerVerifier,
	onReject func(remote net.Addr, err error),
) (net.Conn, error) {
	if expectedPID <= 0 {
		_ = ln.Close()
		return nil, ErrInvalidPeerPID
	}
	if verify == nil {
		verify = VerifyLoopbackPeerPID
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		_ = ln.Close()
		return nil, err
	}
	stopCancel := context.AfterFunc(ctx, func() {
		_ = ln.Close()
	})
	defer stopCancel()

	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			return nil, err
		}
		if err := verify(conn, expectedPID); err != nil {
			remote := conn.RemoteAddr()
			_ = conn.Close()
			if onReject != nil {
				onReject(remote, err)
			}
			continue
		}
		_ = ln.Close()
		return conn, nil
	}
}
