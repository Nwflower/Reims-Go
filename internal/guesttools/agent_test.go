package guesttools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"
)

func TestAgentFrames(t *testing.T) {
	var buf bytes.Buffer
	if err := writeAgentFrame(&buf, "a"); err != nil || buf.String() != "\x03\x00\x00\x00\"a\"" {
		t.Fatalf("%q %v", buf.String(), err)
	}
	for _, bad := range [][]byte{{0, 0, 0, 0}, {1, 0, 16, 0}, {1}, {2, 0, 0, 0, '{'}, {1, 0, 0, 0, 'x'}} {
		var value any
		if readAgentFrame(bytes.NewReader(bad), &value) == nil {
			t.Fatalf("accepted %x", bad)
		}
	}
	if writeAgentFrame(io.Discard, make([]byte, maxAgentFrame)) == nil {
		t.Fatal("oversized request")
	}
}

func agentPeer(t *testing.T, c net.Conn, version int, id uint64, caps []AgentCapability) {
	t.Helper()
	var req agentRequest
	if err := readAgentFrame(c, &req); err != nil || req.Method != "hello" || req.ID != 1 || req.Version != 1 {
		t.Errorf("hello %+v %v", req, err)
		return
	}
	data, _ := json.Marshal(agentHello{caps})
	if err := writeAgentFrame(c, agentResponse{Version: version, ID: id, Result: data}); err != nil {
		t.Error(err)
	}
}

func TestAgentVsockNegotiation(t *testing.T) {
	src, dst := net.Pipe()
	defer dst.Close()
	addr := VsockAddr{1 << 40, 8000}
	transport := VsockTransport{addr, func(ctx context.Context, v VsockAddr) (net.Conn, error) {
		if v != addr {
			t.Fatal(v)
		}
		return src, nil
	}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		agentPeer(t, dst, 1, 1, []AgentCapability{AgentResize, AgentDrivers, "future"})
		var req agentRequest
		if err := readAgentFrame(dst, &req); err != nil || req.ID != 2 || req.Method != "display.resize" {
			t.Errorf("%+v %v", req, err)
			return
		}
		if err := writeAgentFrame(dst, agentResponse{Version: 1, ID: 2, Result: json.RawMessage("true")}); err != nil {
			t.Error(err)
		}
		if err := readAgentFrame(dst, &req); err != nil {
			t.Error(err)
			return
		}
		if err := writeAgentFrame(dst, agentResponse{Version: 1, ID: 4, Result: json.RawMessage("null")}); err != nil {
			t.Error(err)
		}
	}()
	a, err := (AgentConnector{transport}).SelectGuestAgent(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if a.Supports(AgentClipboard) || a.Supports("future") || !a.Supports(AgentDrivers) {
		t.Fatal("bad negotiated set")
	}
	if err := a.Call(t.Context(), AgentMount, nil, nil); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatal(err)
	}
	var ok bool
	if err := a.Call(t.Context(), AgentResize, map[string]int{"width": 100, "height": 80}, &ok); err != nil || !ok {
		t.Fatal(err)
	}
	if err := a.Call(t.Context(), AgentDrivers, nil, nil); err == nil || a.Supports(AgentResize) {
		t.Fatal("mismatched id did not invalidate transport")
	}
	<-done
}

func TestAgentFallback(t *testing.T) {
	a, err := (AgentConnector{nil}).SelectGuestAgent(t.Context())
	if a != nil || err != nil || a.Supports(AgentDrop) {
		t.Fatal(a, err)
	}
	for _, tr := range []GuestAgentTransport{VsockTransport{Guest: VsockAddr{2, 3}}, LoopbackTransport{netip.MustParseAddrPort("192.0.2.1:9")}} {
		if a, err := (AgentConnector{tr}).SelectGuestAgent(t.Context()); a != nil || err == nil {
			t.Fatal(a, err)
		}
	}
	for _, v := range []int{1, 2} {
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		done := make(chan struct{})
		go func() {
			defer close(done)
			c, err := ln.Accept()
			if err != nil {
				t.Error(err)
				return
			}
			defer c.Close()
			c.SetDeadline(time.Now().Add(4 * time.Second))
			caps := []AgentCapability{"unknown"}
			if v == 2 {
				caps = agentCapabilities
			}
			agentPeer(t, c, v, 1, caps)
			if _, err := c.Read(make([]byte, 1)); err != io.EOF {
				t.Errorf("probe leaked: %v", err)
			}
		}()
		a, err := (AgentConnector{LoopbackTransport{ln.Addr().(*net.TCPAddr).AddrPort()}}).SelectGuestAgent(t.Context())
		if a != nil || err == nil {
			t.Fatal(a, err)
		}
		<-done
	}
}

func TestAgentCancelClosesStream(t *testing.T) {
	src, dst := net.Pipe()
	defer dst.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { var req agentRequest; _ = readAgentFrame(dst, &req); cancel() }()
	a, err := (AgentConnector{VsockTransport{VsockAddr{3, 4}, func(context.Context, VsockAddr) (net.Conn, error) { return src, nil }}}).SelectGuestAgent(ctx)
	if a != nil || !errors.Is(err, context.Canceled) {
		t.Fatal(a, err)
	}
}
