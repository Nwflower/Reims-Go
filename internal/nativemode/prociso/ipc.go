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
	"time"

	"github.com/Nwflower/reims-go/internal/nativemode/journal"
)

// MaxIPCFrameBytes caps every single JSON-lines control frame at 64 KiB per
// native-mode-windows-v1.md §8.
const MaxIPCFrameBytes = 64 * 1024

var (
	// ErrIPCUnauthorized indicates an identity or ticket rejection.
	ErrIPCUnauthorized = errors.New("native-mode IPC peer authorization failed")
	// ErrIPCFrameTooLarge indicates an incoming JSON line exceeded 64 KiB.
	ErrIPCFrameTooLarge = errors.New("native-mode IPC frame exceeds 64 KiB limit")
)

// RPCRejection distinguishes an explicit negative reply from a transport error.
type RPCRejection string

func (r RPCRejection) Error() string { return string(r) }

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

// MatchesProcess binds the OS-reported pipe peer to the original process,
// including its kernel birth time. A reused PID has no authority.
func MatchesProcess(pid uint32, want journal.ProcessIdentity) bool {
	if pid == 0 || want.PID != pid || want.CreateTime100ns <= 0 {
		return false
	}
	ct, ok := journal.ProcessCreateTime100ns(pid)
	if !ok || ct != want.CreateTime100ns {
		return false
	}
	live, err := journal.ProcessAliveCheck(pid, ct)
	return err == nil && live
}

// DialLocalIPC authenticates a local peer with a single-use ticket.
func DialLocalIPC(endpointName, ticket string) (*LocalIPCClient, error) {
	return DialLocalIPCContext(context.Background(), endpointName, ticket)
}

// DialLocalIPCContext bounds the handshake by ctx.
func DialLocalIPCContext(ctx context.Context, endpointName, ticket string) (*LocalIPCClient, error) {
	return dialLocalIPC(ctx, endpointName, ticket, nil)
}

// DialProcessIPC verifies the server before disclosing a single-use ticket.
func DialProcessIPC(ctx context.Context, endpoint, ticket string, expected journal.ProcessIdentity) (*LocalIPCClient, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if expected.PID == 0 || expected.CreateTime100ns <= 0 {
		return nil, ErrIPCUnauthorized
	}
	return dialLocalIPC(ctx, endpoint, ticket, &expected)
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
	allowed []journal.ProcessIdentity
	mu      sync.Mutex
	closed  bool
	conns   map[io.Closer]struct{}
	wg      sync.WaitGroup
}

func newConnTracker(allowed []journal.ProcessIdentity) *connTracker {
	return &connTracker{conns: make(map[io.Closer]struct{}), allowed: append([]journal.ProcessIdentity(nil), allowed...)}
}

// Check static owner bindings before ticket consumption. An unrelated
// same-user process must not be able to spend the watchdog's only ticket.
func (t *connTracker) allows(pid uint32) bool {
	for _, owner := range t.allowed {
		if MatchesProcess(pid, owner) {
			return true
		}
	}
	return len(t.allowed) == 0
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
		t.serveIPCConnection(rw, peer, expectedUserSID, tickets, handler)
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

func (t *connTracker) serveIPCConnection(rw io.ReadWriteCloser, peer PeerIdentity, expectedUserSID string, tickets *journal.TicketStore, handler IPCHandler) {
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
			if req.Method != "auth" || !t.allows(peer.PID) || AuthenticatePeer(peer, expectedUserSID, tickets, req.Ticket) != nil {
				// A Windows pipe disconnect can discard the denial before the
				// client reads it. Let the client close its end after rejection.
				if WriteBoundedJSON(rw, IPCResponse{Error: ErrIPCUnauthorized.Error()}) == nil {
					stop := time.AfterFunc(time.Second, func() { _ = rw.Close() })
					_, _ = br.ReadByte()
					stop.Stop()
				}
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
	var rejection RPCRejection
	if err == nil || errors.Is(err, ErrIPCUnauthorized) || errors.As(err, &rejection) {
		return err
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
			return ErrIPCUnauthorized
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
			if resp.Error == ErrIPCUnauthorized.Error() {
				return ErrIPCUnauthorized
			}
			return RPCRejection(resp.Error)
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
