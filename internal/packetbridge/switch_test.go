//go:build windows || linux

package packetbridge

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/testutil/socketdir"
	"github.com/Nwflower/reims-go/pkg/atomicfile"
)

func switchFixture(t *testing.T, wrongExe bool) (*Bridge, int64) {
	t.Helper()
	dir := socketdir.NewAbsolute(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if wrongExe {
		exe = filepath.Join(dir, filepath.Base(exe))
		if err := os.WriteFile(exe, []byte("wrong image"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	created, ok := host.ProcessCreateTime(uint32(os.Getpid()))
	if !ok || created <= 0 {
		t.Fatal("missing test process creation time")
	}
	// Even a matching legacy PID must never authorize this transport.
	if err := os.WriteFile(filepath.Join(dir, "qemu.pid"), []byte(fmt.Sprint(os.Getpid())), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := Config{VMDir: dir, FyRunPath: exe, SocketPath: testSwitchEndpoint(dir)}
	listener, err := openBridgeListener(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	frame := testHostIPFrame(4, 17, 0)
	mac := net.HardwareAddr(frame[6:12])
	hub := &uplinkHub{
		hostMAC: mac, refs: 1, bridges: map[*Bridge]bool{},
		host:     &hostLink{mac: mac, mtu: 9000, addresses: map[string]bool{"192.0.2.10": true}},
		hostSend: make(chan hostPacket, 2),
	}
	b := hub.connectBridge(cfg, frame[:6], listener)
	t.Cleanup(b.Close)
	return b, created
}

func publishSwitchState(t *testing.T, b *Bridge, pid int, created int64) {
	t.Helper()
	state := map[string]any{"pid": pid, "created_at": created, "endpoint": "control", "headless": true}
	if err := atomicfile.WriteJSON(filepath.Join(b.cfg.VMDir, "fyrun.state.json"), state, 0600); err != nil {
		t.Fatal(err)
	}
}

func switchClient(t *testing.T, b *Bridge) net.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	client, err := dialTestSwitch(ctx, b.SocketPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if err := client.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return client
}

func checkSwitchHello(t *testing.T, client net.Conn) {
	t.Helper()
	var hello [5]byte
	if _, err := io.ReadFull(client, hello[:]); err != nil || string(hello[:]) != "RVS1\x00" {
		t.Fatalf("expected non-NAT greeting, got %x, %v", hello, err)
	}
}

func expectSwitchClosed(t *testing.T, client net.Conn) {
	t.Helper()
	var first [1]byte
	n, err := client.Read(first[:])
	if n != 0 || err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("expected immediate disconnect, read %x, %v", first[:n], err)
	}
}

func TestSwitchRejectsUnregisteredPeersBeforeHello(t *testing.T) {
	for _, tc := range []struct {
		name       string
		pidOffset  int
		timeOffset int64
		wrongExe   bool
	}{
		{"pid", 1, 0, false}, {"creation", 0, 1, false}, {"executable", 0, 0, true},
		{"zero timestamp", 0, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, created := switchFixture(t, tc.wrongExe)
			if tc.name == "zero timestamp" {
				created = 0
			}
			publishSwitchState(t, b, os.Getpid()+tc.pidOffset, created+tc.timeOffset)
			expectSwitchClosed(t, switchClient(t, b))
		})
	}
}

func TestSwitchGuestAndHostOffload(t *testing.T) {
	b, created := switchFixture(t, false)
	client := switchClient(t, b)
	pending, stop := context.WithTimeout(t.Context(), 60*time.Millisecond)
	defer stop()
	if err := b.WaitConnected(pending); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("published before state was written: %v", err)
	}
	publishSwitchState(t, b, os.Getpid(), created)
	checkSwitchHello(t, client)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := b.WaitConnected(ctx); err != nil {
		t.Fatal(err)
	}

	guest := testHostIPFrame(4, 17, 258)
	copy(guest[:6], b.hub.hostMAC)
	copy(guest[6:12], b.translator.guest)
	guest[29], guest[33] = 20, 10
	// 300 bytes, fragmented across pipe writes.
	for _, part := range [][]byte{{1}, {44}, guest[:30], guest[30:]} {
		if _, err := client.Write(part); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case got := <-b.hub.hostSend:
		if got.bridge != b || !bytes.Equal(got.frame, guest) {
			t.Fatal("guest frame changed in transit")
		}
	case <-ctx.Done():
		t.Fatal("no guest frame on host path")
	}

	// A jumbo-MTU host still segments LSO frames to the switch's limit.
	b.enqueue(make([]byte, 2049))
	frame := testHostIPFrame(4, 6, 4100)
	b.hub.dispatchInbound(frame)
	var payload []byte
	for len(payload) < 4100 {
		var header [2]byte
		if _, err := io.ReadFull(client, header[:]); err != nil {
			t.Fatal(err)
		}
		n := binary.BigEndian.Uint16(header[:])
		if n <= 66 || n > 2048 {
			t.Fatalf("invalid switch frame length %d", n)
		}
		packet := make([]byte, n)
		if _, err := io.ReadFull(client, packet); err != nil {
			t.Fatal(err)
		}
		assertTransportChecksum(t, packet[14:], 4, 6, 20)
		payload = append(payload, packet[66:]...)
	}
	if !bytes.Equal(payload, frame[66:]) || b.Dropped() != 1 {
		t.Fatalf("payload %d, drops %d", len(payload), b.Dropped())
	}
	b.Close()
	expectSwitchClosed(t, client)
	if err := b.WaitConnected(ctx); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("closed bridge: %v", err)
	}
}

func TestSwitchRejectsInvalidHeaderAndReauthenticates(t *testing.T) {
	b, created := switchFixture(t, false)
	publishSwitchState(t, b, os.Getpid(), created)
	for _, header := range [][]byte{{0, 0}, {0, 13}, {8, 1}, {255, 255}, []byte("RVS1")} {
		client := switchClient(t, b)
		checkSwitchHello(t, client)
		if _, err := client.Write(header); err != nil {
			t.Fatal(err)
		}
		expectSwitchClosed(t, client)
	}
	publishSwitchState(t, b, os.Getpid(), created+1)
	expectSwitchClosed(t, switchClient(t, b))
	if err := os.WriteFile(filepath.Join(b.cfg.VMDir, "fyrun.state.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	expectSwitchClosed(t, switchClient(t, b))
}

func TestSwitchCloseWhileAwaitingState(t *testing.T) {
	b, _ := switchFixture(t, false)
	client := switchClient(t, b)
	b.Close()
	expectSwitchClosed(t, client)
}
