package guesttools

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"slices"
	"sync"
	"time"
)

// GuestAgentTransport returns a connected, VM-bound STREAM. The VMM backend
// owns packet sequencing, credit and reset. See docs/guest-agent-vsock-v1.md.
type GuestAgentTransport interface {
	DialAgent(context.Context) (net.Conn, error)
}

type VsockAddr struct {
	CID  uint64
	Port uint32
}

type VsockTransport struct {
	Guest      VsockAddr
	DialStream func(context.Context, VsockAddr) (net.Conn, error)
}

func (v VsockTransport) DialAgent(ctx context.Context) (net.Conn, error) {
	if v.Guest.CID < 3 || v.Guest.Port == 0 || v.DialStream == nil {
		return nil, errors.ErrUnsupported
	}
	return v.DialStream(ctx, v.Guest)
}

// LoopbackTransport is for an explicitly bound local bridge or test fixture.
type LoopbackTransport struct{ Address netip.AddrPort }

func (l LoopbackTransport) DialAgent(ctx context.Context) (net.Conn, error) {
	if !l.Address.Addr().IsLoopback() || l.Address.Port() == 0 {
		return nil, errors.ErrUnsupported
	}
	return (&net.Dialer{}).DialContext(ctx, "tcp", l.Address.String())
}

type AgentCapability string

const (
	AgentClipboard AgentCapability = "clipboard"
	AgentMount     AgentCapability = "shared-dir.mount"
	AgentDrop      AgentCapability = "drag-drop"
	AgentResize    AgentCapability = "display.resize"
	AgentDrivers   AgentCapability = "drivers.metadata"
	maxAgentFrame                  = 1 << 20
)

var agentCapabilities = []AgentCapability{AgentClipboard, AgentMount, AgentDrop, AgentResize, AgentDrivers}

type agentHello struct {
	Capabilities []AgentCapability `json:"capabilities"`
}
type agentRequest struct {
	Version int    `json:"v"`
	ID      uint64 `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params"`
}
type agentResponse struct {
	Version int             `json:"v"`
	ID      uint64          `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   string          `json:"error,omitempty"`
}

func writeAgentFrame(w io.Writer, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if len(data) > maxAgentFrame {
		return errors.New("agent request too large")
	}
	var header [4]byte
	binary.LittleEndian.PutUint32(header[:], uint32(len(data)))
	for _, buf := range [][]byte{header[:], data} {
		if n, err := w.Write(buf); err != nil {
			return err
		} else if n != len(buf) {
			return io.ErrShortWrite
		}
	}
	return nil
}
func readAgentFrame(r io.Reader, value any) error {
	var header [4]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return err
	}
	n := binary.LittleEndian.Uint32(header[:])
	if n == 0 || n > maxAgentFrame {
		return fmt.Errorf("invalid agent frame length %d", n)
	}
	data := make([]byte, n)
	if _, err := io.ReadFull(r, data); err != nil {
		return err
	}
	return json.Unmarshal(data, value)
}

type GuestAgent struct {
	conn      net.Conn
	caps      []AgentCapability
	gate      chan struct{}
	id        uint64
	closeOnce sync.Once
	closed    chan struct{}
}

func (a *GuestAgent) Close() error {
	var err error
	a.closeOnce.Do(func() { close(a.closed); err = a.conn.Close() })
	return err
}

type AgentConnector struct{ Transport GuestAgentTransport }

// SelectGuestAgent returns nil for the existing script bridge when no native
// channel is configured. A failed probe also returns nil, with diagnostics.
// Operations are never retried across transports.
func (ac AgentConnector) SelectGuestAgent(ctx context.Context) (*GuestAgent, error) {
	t := ac.Transport
	if t == nil {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	conn, err := t.DialAgent(ctx)
	if err != nil {
		return nil, err
	}
	if conn == nil {
		return nil, errors.New("agent transport returned no stream")
	}
	a := &GuestAgent{conn: conn, gate: make(chan struct{}, 1), closed: make(chan struct{})}
	var hello agentHello
	if err := a.exchange(ctx, "hello", agentHello{agentCapabilities}, &hello); err != nil {
		a.Close()
		return nil, err
	}
	for _, cap := range agentCapabilities {
		if slices.Contains(hello.Capabilities, cap) {
			a.caps = append(a.caps, cap)
		}
	}
	if len(a.caps) == 0 {
		a.Close()
		return nil, errors.ErrUnsupported
	}
	return a, nil
}

// Supports selects the legacy implementation per missing capability. Caller
// policy (including disabled extensions) must be checked independently.
func (a *GuestAgent) Supports(cap AgentCapability) bool {
	if a == nil {
		return false
	}
	select {
	case <-a.closed:
		return false
	default:
		return slices.Contains(a.caps, cap)
	}
}

func (a *GuestAgent) Call(ctx context.Context, cap AgentCapability, params, result any) error {
	if !a.Supports(cap) {
		return errors.ErrUnsupported
	}
	return a.exchange(ctx, string(cap), params, result)
}

func (a *GuestAgent) exchange(ctx context.Context, method string, params, result any) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-a.closed:
		return net.ErrClosed
	case a.gate <- struct{}{}:
	}
	defer func() { <-a.gate }()
	if err := ctx.Err(); err != nil {
		return err
	}
	// An interrupted stream may contain a partial frame. Discard the session.
	stop := context.AfterFunc(ctx, func() { a.Close() })
	defer stop()
	a.id++
	err := writeAgentFrame(a.conn, agentRequest{1, a.id, method, params})
	var reply agentResponse
	if err == nil {
		err = readAgentFrame(a.conn, &reply)
	}
	if !stop() || err != nil {
		a.Close()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	if reply.Version != 1 || reply.ID != a.id || (reply.Error == "") == (len(reply.Result) == 0) {
		a.Close()
		return errors.New("invalid guest agent reply")
	}
	if reply.Error != "" {
		return fmt.Errorf("guest agent: %s", reply.Error)
	}
	if result == nil {
		return nil
	}
	return json.Unmarshal(reply.Result, result)
}
