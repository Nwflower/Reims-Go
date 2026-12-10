package sidecarproc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

const MaxRPCFrameBytes = 8 << 20 // 8 MiB per JSON-RPC frame (large blobs go via file paths, §8)

// RPCMethodNotFound is the code a peer answers for a method it does not serve.
const RPCMethodNotFound = -32601

// RPCInvalidParams is the code a peer answers for a request whose params the
// contract does not accept, such as a field the method does not define.
const RPCInvalidParams = -32602

// RPCError is a JSON-RPC 2.0 error object.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func (e *RPCError) Error() string {
	return fmt.Sprintf("rpc error %d: %s", e.Code, e.Message)
}

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// RPCRequestHandler handles inbound JSON-RPC requests from the peer.
type RPCRequestHandler func(ctx context.Context, params json.RawMessage) (any, error)

// RPCConn implements bidirectional Content-Length framed JSON-RPC 2.0 over
// stdio pipes with a single writer goroutine and bounded queue (§8).
type RPCConn struct {
	r           *bufio.Reader
	w           io.Writer
	writeCh     chan []byte
	writeSlots  chan struct{}
	writeDone   chan struct{}
	writeSealed chan struct{}
	closeCh     chan struct{}
	closeOnce   sync.Once

	nextID     atomic.Uint64
	mu         sync.Mutex
	writeMu    sync.Mutex
	pending    map[string]chan rpcEnvelope
	handlers   map[string]RPCRequestHandler
	inboundSem chan struct{}
	closed     bool
	writeErr   error
	doneCh     chan struct{}
}

var errRPCWriteClosed = errors.New("rpc write side closed")

// NewRPCConn starts reader and single-writer goroutines over r and w.
func NewRPCConn(r io.Reader, w io.Writer) *RPCConn {
	const writeQueueCapacity = 64
	c := &RPCConn{
		r:           bufio.NewReaderSize(r, 64*1024),
		w:           w,
		writeCh:     make(chan []byte, writeQueueCapacity+1), // 64 normal frames + 1 reserved end marker
		writeSlots:  make(chan struct{}, writeQueueCapacity),
		writeDone:   make(chan struct{}),
		writeSealed: make(chan struct{}),
		closeCh:     make(chan struct{}),
		pending:     make(map[string]chan rpcEnvelope),
		handlers:    make(map[string]RPCRequestHandler),
		inboundSem:  make(chan struct{}, 32),
		doneCh:      make(chan struct{}),
	}
	go c.writeLoop()
	go c.readLoop()
	return c
}

// Done returns a channel that is closed when the connection's read loop exits.
func (c *RPCConn) Done() <-chan struct{} {
	return c.doneCh
}

// Handle registers a handler for inbound peer requests of method.
func (c *RPCConn) Handle(method string, h RPCRequestHandler) {
	c.mu.Lock()
	c.handlers[method] = h
	c.mu.Unlock()
}

// Call sends a JSON-RPC 2.0 request and waits for the response or ctx cancellation.
func (c *RPCConn) Call(ctx context.Context, method string, params any, out any) error {
	if c.writesSealed() {
		return errRPCWriteClosed
	}
	idNum := c.nextID.Add(1)
	idKey := strconv.FormatUint(idNum, 10)
	var rawParams json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return err
		}
		rawParams = b
	}
	env := rpcEnvelope{
		JSONRPC: "2.0",
		ID:      json.RawMessage(idKey),
		Method:  method,
		Params:  rawParams,
	}
	payload, err := json.Marshal(env)
	if err != nil {
		return err
	}

	respCh := make(chan rpcEnvelope, 1)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return errors.New("rpc connection closed")
	}
	c.pending[idKey] = respCh
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		delete(c.pending, idKey)
		c.mu.Unlock()
	}()

	if err := c.enqueue(ctx, payload); err != nil {
		return err
	}

	select {
	case resp, ok := <-respCh:
		if !ok {
			return errors.New("rpc connection closed while awaiting response")
		}
		if resp.Error != nil {
			return resp.Error
		}
		if out != nil && len(resp.Result) > 0 && string(resp.Result) != "null" {
			return json.Unmarshal(resp.Result, out)
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-c.closeCh:
		return errors.New("rpc connection closed")
	case <-c.doneCh:
		return errors.New("rpc connection closed")
	}
}

// Notify sends a JSON-RPC 2.0 notification (no response expected).
func (c *RPCConn) Notify(ctx context.Context, method string, params any) error {
	if c.writesSealed() {
		return errRPCWriteClosed
	}
	var rawParams json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return err
		}
		rawParams = b
	}
	env := rpcEnvelope{
		JSONRPC: "2.0",
		Method:  method,
		Params:  rawParams,
	}
	payload, err := json.Marshal(env)
	if err != nil {
		return err
	}
	return c.enqueue(ctx, payload)
}

func (c *RPCConn) writesSealed() bool {
	select {
	case <-c.writeSealed:
		return true
	default:
		return false
	}
}

func (c *RPCConn) enqueue(ctx context.Context, payload []byte) error {
	select {
	case c.writeSlots <- struct{}{}:
	case <-c.writeSealed:
		return errRPCWriteClosed
	case <-ctx.Done():
		if c.writesSealed() {
			return errRPCWriteClosed
		}
		return ctx.Err()
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.writesSealed() {
		<-c.writeSlots
		return errRPCWriteClosed
	}
	// The reserved slot lets us publish the frame while holding the seal lock.
	c.writeCh <- payload
	return nil
}

// FinishWrites drains frames queued before the end marker and stops the writer.
// It is only used when retiring the connection.
func (c *RPCConn) FinishWrites(ctx context.Context) error {
	c.writeMu.Lock()
	if !c.writesSealed() {
		close(c.writeSealed)
		// The extra slot in writeCh lets the end marker be published while
		// holding writeMu even when all 64 normal frame slots are full.
		c.writeCh <- nil
	}
	c.writeMu.Unlock()

	select {
	case <-c.writeDone:
		return c.writeErr
	default:
	}
	select {
	case <-c.writeDone:
		return c.writeErr
	case <-c.closeCh:
		select {
		case <-c.writeDone:
			return c.writeErr
		default:
			return errRPCWriteClosed
		}
	case <-ctx.Done():
		return ctx.Err()
	}
}

// WriterDone closes when the writer returns from its last pipe operation.
func (c *RPCConn) WriterDone() <-chan struct{} { return c.writeDone }

func (c *RPCConn) writeLoop() {
	err := c.writeFrames()
	c.writeMu.Lock()
	if !c.writesSealed() {
		close(c.writeSealed)
	}
	c.writeErr = err
	close(c.writeDone)
	c.writeMu.Unlock()
	if err != nil {
		c.Close()
	}
}

func (c *RPCConn) writeFrames() error {
	for {
		var payload []byte
		select {
		case payload = <-c.writeCh:
			if payload != nil {
				<-c.writeSlots
			}
		case <-c.closeCh:
			return errRPCWriteClosed
		}
		// A queued frame or end marker may be ready when Close wins.
		select {
		case <-c.closeCh:
			return errRPCWriteClosed
		default:
		}
		if payload == nil {
			return nil
		}
		header := fmt.Sprintf("Content-Length: %d\r\n\r\n", len(payload))
		if _, err := io.WriteString(c.w, header); err != nil {
			return err
		}
		if _, err := c.w.Write(payload); err != nil {
			return err
		}
	}
}

func (c *RPCConn) readLoop() {
	defer func() {
		c.Close()
		close(c.doneCh)
	}()
	for {
		frame, err := readContentLengthFrame(c.r)
		if err != nil {
			return
		}
		var env rpcEnvelope
		if err := json.Unmarshal(frame, &env); err != nil {
			continue
		}
		if env.Method != "" {
			// Bounded inbound concurrency so a misbehaving sidecar cannot spawn
			// unbounded goroutines in the host.
			select {
			case c.inboundSem <- struct{}{}:
				go func(e rpcEnvelope) {
					defer func() { <-c.inboundSem }()
					c.dispatchInbound(e)
				}(env)
			case <-c.closeCh:
				return
			}
			continue
		}
		if len(env.ID) > 0 {
			key := strings.TrimSpace(string(env.ID))
			c.mu.Lock()
			ch := c.pending[key]
			delete(c.pending, key)
			if ch != nil {
				select {
				case ch <- env:
				default:
				}
			}
			c.mu.Unlock()
		}
	}
}

func (c *RPCConn) dispatchInbound(env rpcEnvelope) {
	c.mu.Lock()
	h := c.handlers[env.Method]
	c.mu.Unlock()

	if h == nil {
		if len(env.ID) > 0 {
			c.sendResponse(env.ID, nil, &RPCError{Code: RPCMethodNotFound, Message: "method not found: " + env.Method})
		}
		return
	}
	res, err := h(context.Background(), env.Params)
	if len(env.ID) == 0 {
		return // notification
	}
	if err != nil {
		// A handler that names a JSON-RPC code keeps it, so a rejected request
		// is distinguishable from a failed one.
		var rpcErr *RPCError
		if errors.As(err, &rpcErr) {
			c.sendResponse(env.ID, nil, rpcErr)
			return
		}
		c.sendResponse(env.ID, nil, &RPCError{Code: -32000, Message: err.Error()})
		return
	}
	c.sendResponse(env.ID, res, nil)
}

func (c *RPCConn) sendResponse(id json.RawMessage, result any, rpcErr *RPCError) {
	env := rpcEnvelope{
		JSONRPC: "2.0",
		ID:      id,
		Error:   rpcErr,
	}
	if rpcErr == nil {
		if result == nil {
			env.Result = json.RawMessage("null")
		} else if b, err := json.Marshal(result); err == nil {
			env.Result = b
		}
	}
	if b, err := json.Marshal(env); err == nil {
		_ = c.enqueue(context.Background(), b)
	}
}

// Close closes the RPC connection and fails all pending outbound calls.
func (c *RPCConn) Close() {
	c.closeOnce.Do(func() {
		c.writeMu.Lock()
		if !c.writesSealed() {
			close(c.writeSealed)
		}
		close(c.closeCh)
		c.writeMu.Unlock()
		c.mu.Lock()
		c.closed = true
		for id := range c.pending {
			delete(c.pending, id)
		}
		c.mu.Unlock()
	})
}

func readContentLengthFrame(r *bufio.Reader) ([]byte, error) {
	const (
		maxHeaderLines = 64
		maxHeaderBytes = 8 * 1024
	)
	contentLen := -1
	for lines := 0; ; lines++ {
		if lines >= maxHeaderLines {
			return nil, errors.New("RPC header line limit exceeded")
		}
		var rawLine []byte
		for {
			chunk, isPrefix, err := r.ReadLine()
			if err != nil {
				return nil, err
			}
			if len(rawLine)+len(chunk) > maxHeaderBytes {
				return nil, errors.New("RPC header line exceeds 8 KiB limit")
			}
			rawLine = append(rawLine, chunk...)
			if !isPrefix {
				break
			}
		}
		line := string(rawLine)
		if line == "" {
			break
		}
		k, v, ok := strings.Cut(line, ":")
		if ok && strings.EqualFold(strings.TrimSpace(k), "Content-Length") {
			n, err := strconv.Atoi(strings.TrimSpace(v))
			if err != nil || n < 0 || n > MaxRPCFrameBytes {
				return nil, fmt.Errorf("invalid Content-Length %q", v)
			}
			contentLen = n
		}
	}
	if contentLen < 0 {
		return nil, errors.New("missing Content-Length header")
	}
	buf := make([]byte, contentLen)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	return buf, nil
}
