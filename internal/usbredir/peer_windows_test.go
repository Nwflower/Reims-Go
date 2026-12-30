//go:build windows

package usbredir

import (
	"context"
	"errors"
	"net"
	"os"
	"testing"
	"time"
)

func TestVerifyLoopbackPeerPIDWindows(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	clientDone := make(chan net.Conn, 1)
	dialErrCh := make(chan error, 1)
	go func() {
		c, dialErr := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
		if dialErr != nil {
			dialErrCh <- dialErr
			_ = ln.Close()
			return
		}
		clientDone <- c
	}()

	srvConn, err := ln.Accept()
	if err != nil {
		select {
		case dialErr := <-dialErrCh:
			t.Fatalf("client dial failed: %v", dialErr)
		default:
			t.Fatalf("accept: %v", err)
		}
	}
	defer srvConn.Close()

	cliConn := <-clientDone
	if cliConn == nil {
		t.Fatal("client dial failed")
	}
	defer cliConn.Close()

	selfPID := os.Getpid()
	if err := VerifyLoopbackPeerPID(srvConn, selfPID); err != nil {
		t.Fatalf("VerifyLoopbackPeerPID(selfPID=%d) failed: %v", selfPID, err)
	}

	wrongPID := selfPID + 1
	if err := VerifyLoopbackPeerPID(srvConn, wrongPID); !errors.Is(err, ErrPeerPIDMismatch) {
		t.Fatalf("VerifyLoopbackPeerPID(wrongPID=%d) = %v, want ErrPeerPIDMismatch", wrongPID, err)
	}
}

func TestAcceptVerifiedPeerRejectsUnauthorizedThenAcceptsVerified(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	attempts := 0
	verify := func(_ net.Conn, expectedPID int) error {
		attempts++
		if attempts == 1 {
			return ErrPeerPIDMismatch
		}
		if expectedPID != 4242 {
			return ErrPeerPIDMismatch
		}
		return nil
	}

	rejected := make(chan error, 1)
	accepted := make(chan net.Conn, 1)
	acceptErr := make(chan error, 1)
	go func() {
		c, err := AcceptVerifiedPeer(ctx, ln, 4242, verify, func(_ net.Addr, rErr error) {
			rejected <- rErr
		})
		if err != nil {
			acceptErr <- err
			return
		}
		accepted <- c
	}()

	// First connection is rejected (unauthorized peer).
	rogue, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatalf("dial rogue: %v", err)
	}
	defer rogue.Close()

	select {
	case rErr := <-rejected:
		if !errors.Is(rErr, ErrPeerPIDMismatch) {
			t.Fatalf("rejected err = %v, want ErrPeerPIDMismatch", rErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for rogue rejection")
	}

	// Second connection succeeds and closes the listener (single-accept).
	legit, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatalf("dial legit: %v", err)
	}
	defer legit.Close()

	select {
	case c := <-accepted:
		defer c.Close()
	case err := <-acceptErr:
		t.Fatalf("AcceptVerifiedPeer failed: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for verified peer")
	}

	// Listener must be closed after single-accept.
	if extra, err := net.DialTimeout("tcp", ln.Addr().String(), 200*time.Millisecond); err == nil {
		_ = extra.Close()
		t.Fatal("expected listener to be closed after verified peer accepted")
	}
}
