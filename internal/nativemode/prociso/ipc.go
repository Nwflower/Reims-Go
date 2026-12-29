package prociso

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/Nwflower/reims-go/internal/nativemode/journal"
)

// MaxIPCFrameBytes caps every single JSON-lines control frame at 64 KiB per
// native-mode-windows-v1.md §8.
const MaxIPCFrameBytes = 64 * 1024

var (
	// ErrIPCUnauthorized indicates a peer failed ticket or same-user SID checks.
	ErrIPCUnauthorized = errors.New("native-mode IPC peer authorization failed")
	// ErrIPCFrameTooLarge indicates an incoming JSON line exceeded 64 KiB.
	ErrIPCFrameTooLarge = errors.New("native-mode IPC frame exceeds 64 KiB limit")
)

// IPCRequest is one bounded JSON-lines request between Agent, Watchdog, or Broker.
type IPCRequest struct {
	Ticket string          `json:"ticket,omitempty"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

// IPCResponse is one bounded JSON-lines response.
type IPCResponse struct {
	OK      bool            `json:"ok"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   string          `json:"error,omitempty"`
	Receipt string          `json:"receipt,omitempty"`
	// OnDelivery opts into a read receipt on this authenticated connection.
	// The callback must not block or close the server.
	OnDelivery func(error) `json:"-"`
}

// Deliver writes an unbuffered reply. A successful pipe write alone does not
// prove delivery: disconnecting a Windows pipe can discard unread bytes.
func (r IPCResponse) Deliver(w io.Writer, br *bufio.Reader) (err error) {
	if r.OnDelivery == nil {
		return WriteBoundedJSON(w, r)
	}
	defer func() { r.OnDelivery(err) }()
	r.Receipt = journal.GenerateSessionID()
	if err = WriteBoundedJSON(w, r); err != nil {
		return err
	}
	line, err := ReadBoundedLine(br)
	if err != nil {
		return err
	}
	var receipt string
	if err = json.Unmarshal(line, &receipt); err != nil {
		return err
	}
	if receipt == "" || receipt != r.Receipt {
		return errors.New("invalid IPC delivery receipt")
	}
	return nil
}

// PeerIdentity identifies a connected local IPC client verified by the OS kernel.
type PeerIdentity struct {
	PID     uint32
	UserSID string
}

// ReadBoundedLine reads one newline-delimited frame enforcing MaxIPCFrameBytes.
func ReadBoundedLine(r *bufio.Reader) ([]byte, error) {
	line, err := r.ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) {
		return nil, ErrIPCFrameTooLarge
	}
	if err != nil {
		return nil, err
	}
	if len(line) > MaxIPCFrameBytes {
		return nil, ErrIPCFrameTooLarge
	}
	return line, nil
}

// WriteBoundedJSON encodes v as a single JSON line under MaxIPCFrameBytes.
func WriteBoundedJSON(w io.Writer, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(raw)+1 > MaxIPCFrameBytes {
		return ErrIPCFrameTooLarge
	}
	raw = append(raw, '\n')
	n, err := w.Write(raw)
	if n != len(raw) && err == nil {
		return io.ErrShortWrite
	}
	return err
}

// AuthenticatePeer verifies both same-user SID match and single-use 256-bit
// handshake ticket consumption before serving any privileged IPC method.
func AuthenticatePeer(peer PeerIdentity, expectedUserSID string, tickets *journal.TicketStore, presentedTicket string) error {
	if peer.PID == 0 {
		return fmt.Errorf("%w: missing peer PID", ErrIPCUnauthorized)
	}
	wantSID := strings.TrimSpace(expectedUserSID)
	if wantSID == "" || strings.TrimSpace(peer.UserSID) != wantSID {
		return fmt.Errorf("%w: peer SID %q != expected %q", ErrIPCUnauthorized, peer.UserSID, wantSID)
	}
	if tickets == nil || !tickets.Consume(strings.TrimSpace(presentedTicket)) {
		return fmt.Errorf("%w: invalid, expired, or replayed handshake ticket", ErrIPCUnauthorized)
	}
	return nil
}

// IPCHandler processes one authenticated IPC request after handshake completes.
type IPCHandler func(peer PeerIdentity, req IPCRequest) IPCResponse

type connTracker struct {
	mu     sync.Mutex
	closed bool
	conns  map[io.Closer]struct{}
	wg     sync.WaitGroup
}

func newConnTracker() *connTracker {
	return &connTracker{conns: make(map[io.Closer]struct{})}
}

func (t *connTracker) isClosed() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.closed
}

func (t *connTracker) serve(rw io.ReadWriteCloser, peer PeerIdentity, expectedUserSID string, tickets *journal.TicketStore, handler IPCHandler) bool {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		_ = rw.Close()
		return false
	}
	t.conns[rw] = struct{}{}
	t.wg.Add(1)
	t.mu.Unlock()
	go func() {
		defer t.wg.Done()
		defer func() {
			t.mu.Lock()
			delete(t.conns, rw)
			t.mu.Unlock()
			_ = rw.Close()
		}()
		serveIPCConnection(rw, peer, expectedUserSID, tickets, handler)
	}()
	return true
}

func (t *connTracker) beginClose() (alreadyClosed bool, active []io.Closer) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return true, nil
	}
	t.closed = true
	active = make([]io.Closer, 0, len(t.conns))
	for c := range t.conns {
		active = append(active, c)
	}
	return false, active
}

func serveIPCConnection(rw io.ReadWriter, peer PeerIdentity, expectedUserSID string, tickets *journal.TicketStore, handler IPCHandler) {
	br := bufio.NewReaderSize(rw, MaxIPCFrameBytes+1)
	authed := false
	for {
		line, err := ReadBoundedLine(br)
		if err != nil {
			if errors.Is(err, ErrIPCFrameTooLarge) {
				_ = WriteBoundedJSON(rw, IPCResponse{OK: false, Error: err.Error()})
			}
			return
		}
		trimmed := strings.TrimSpace(string(line))
		if trimmed == "" {
			continue
		}
		var req IPCRequest
		if err := json.Unmarshal([]byte(trimmed), &req); err != nil {
			_ = WriteBoundedJSON(rw, IPCResponse{OK: false, Error: "invalid JSON request"})
			return
		}
		if !authed {
			if req.Method != "auth" {
				_ = WriteBoundedJSON(rw, IPCResponse{OK: false, Error: ErrIPCUnauthorized.Error()})
				return
			}
			if err := AuthenticatePeer(peer, expectedUserSID, tickets, req.Ticket); err != nil {
				_ = WriteBoundedJSON(rw, IPCResponse{OK: false, Error: err.Error()})
				return
			}
			authed = true
			if err := WriteBoundedJSON(rw, IPCResponse{OK: true}); err != nil {
				return
			}
			continue
		}
		resp := handler(peer, req)
		if err := resp.Deliver(rw, br); err != nil {
			return
		}
	}
}

// LocalIPCClient connects to a LocalIPCServer and performs authenticated
// bounded JSON-lines RPC calls.
type LocalIPCClient struct {
	conn io.ReadWriteCloser
	br   *bufio.Reader
	mu   sync.Mutex
}

func runWithConnContext(ctx context.Context, conn io.Closer, fn func() error) error {
	if ctx == nil || ctx.Done() == nil {
		return fn()
	}
	if err := ctx.Err(); err != nil {
		_ = conn.Close()
		return err
	}
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()
	err := fn()
	close(done)
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func newAuthenticatedIPCClient(ctx context.Context, conn io.ReadWriteCloser, ticket string) (*LocalIPCClient, error) {
	c := &LocalIPCClient{
		conn: conn,
		br:   bufio.NewReaderSize(conn, MaxIPCFrameBytes+1),
	}
	err := runWithConnContext(ctx, c.conn, func() error {
		if err := WriteBoundedJSON(c.conn, IPCRequest{Method: "auth", Ticket: ticket}); err != nil {
			return err
		}
		line, err := ReadBoundedLine(c.br)
		if err != nil {
			return err
		}
		var resp IPCResponse
		if err := json.Unmarshal(line, &resp); err != nil {
			return err
		}
		if !resp.OK {
			return fmt.Errorf("%w: %s", ErrIPCUnauthorized, resp.Error)
		}
		return nil
	})
	if err != nil {
		_ = c.Close()
		return nil, err
	}
	return c, nil
}

// Call invokes one authenticated JSON-lines RPC method on the server.
func (c *LocalIPCClient) Call(method string, params any, out any) error {
	return c.CallContext(context.Background(), method, params, out)
}

// CallContext invokes one authenticated JSON-lines RPC method bounded by ctx.
// When ctx expires or cancels, the underlying connection is immediately closed
// (CancelIoEx on Windows pipes) so a hung peer can never block callers indefinitely.
func (c *LocalIPCClient) CallContext(ctx context.Context, method string, params any, out any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	var rawParams json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return err
		}
		rawParams = b
	}
	return runWithConnContext(ctx, c.conn, func() error {
		if err := WriteBoundedJSON(c.conn, IPCRequest{Method: method, Params: rawParams}); err != nil {
			return err
		}
		line, err := ReadBoundedLine(c.br)
		if err != nil {
			return err
		}
		var resp IPCResponse
		if err := json.Unmarshal(line, &resp); err != nil {
			return err
		}
		if !resp.OK {
			return errors.New(resp.Error)
		}
		if out != nil && len(resp.Result) > 0 {
			if err := json.Unmarshal(resp.Result, out); err != nil {
				return err
			}
		}
		if resp.Receipt != "" {
			return WriteBoundedJSON(c.conn, resp.Receipt)
		}
		return nil
	})
}

// Close closes the client IPC connection.
func (c *LocalIPCClient) Close() error {
	if c == nil || c.conn == nil {
		return nil
	}
	return c.conn.Close()
}
