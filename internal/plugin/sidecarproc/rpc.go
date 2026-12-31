package sidecarproc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Nwflower/reims-go/internal/control/vmtrace"
	"github.com/Nwflower/reims-go/pkg/pluginproto"
)

const MaxRPCFrameBytes = pluginproto.MaxRPCFrameBytes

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
	life        context.Context
	stop        context.CancelFunc
	inbound     pluginproto.Inflight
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
	inboundWG  sync.WaitGroup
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
	c.life, c.stop = context.WithCancel(context.Background())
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

// RegisteredFeatures filters a fresh catalog in place. Shared features
// require every stable method in the group, including embedder methods.
func (c *RPCConn) RegisteredFeatures(features []string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	missing := make(map[string]bool)
	for method, spec := range pluginproto.HostMethods {
		if spec.Status == pluginproto.StatusStable && c.handlers[method] == nil {
			missing[pluginproto.Feature(method)] = true
		}
	}
	if missing["host.console.screenshot"] {
		missing["host.console.screenshot.region"] = true
	}
	if missing["host.download"] {
		missing["host.download.timeouts"] = true
		missing["host.download.customMirror"] = true
	}
	return slices.DeleteFunc(features, func(feature string) bool { return missing[feature] })
}

// Call sends a JSON-RPC 2.0 request and waits for the response or ctx cancellation.
func (c *RPCConn) Call(ctx context.Context, method string, params any, out any) error {
	defer vmtrace.StartSpan(ctx, vmtrace.SidecarRPC).End()
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.writesSealed() {
		return errRPCWriteClosed
	}
	idNum := c.nextID.Add(1)
	rawID := json.RawMessage(strconv.FormatUint(idNum, 10))
	idKey := pluginproto.RequestKey(rawID)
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
		ID:      rawID,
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
		cancelCtx, stop := context.WithTimeout(c.life, 100*time.Millisecond)
		defer stop()
		_ = c.Notify(cancelCtx, pluginproto.CancelRequest, pluginproto.CancelParams{ID: env.ID})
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
	return c.publishReserved(payload)
}

func (c *RPCConn) publishReserved(payload []byte) error {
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
		if err := pluginproto.WriteFrame(c.w, payload); err != nil {
			return err
		}
	}
}

func (c *RPCConn) readLoop() {
	defer func() {
		c.Close()
		c.inboundWG.Wait()
		close(c.doneCh)
	}()
	for {
		frame, err := pluginproto.ReadFrame(c.r)
		if err != nil {
			return
		}
		var env rpcEnvelope
		if err := json.Unmarshal(frame, &env); err != nil {
			continue
		}
		if env.Method != "" && pluginproto.InvalidRequestID(env.ID) {
			// An invalid call has no matchable ID. Never wait for the peer
			// to read its error before processing subsequent cancellations.
			select {
			case c.writeSlots <- struct{}{}:
				_ = c.publishReserved([]byte(pluginproto.InvalidIDResponse))
			default:
			}
			continue
		}
		if env.Method == pluginproto.CancelRequest {
			c.inbound.Cancel(env.Params)
			continue
		}
		if env.Method != "" {
			select {
			case c.inboundSem <- struct{}{}:
				ctx, done, ok := c.inbound.Start(c.life, env.ID)
				if !ok {
					return
				}
				c.inboundWG.Add(1)
				go func() {
					defer c.inboundWG.Done()
					defer func() { <-c.inboundSem }()
					defer done()
					c.dispatch(ctx, env)
				}()
			case <-c.closeCh:
				return
			default:
				// Never block the reader behind handlers that may need the next
				// frame (a cancellation or a nested RPC response) to finish.
				if len(env.ID) > 0 {
					ctx, cancel := context.WithTimeout(c.life, 100*time.Millisecond)
					err := c.sendResponse(ctx, env.ID, nil, &RPCError{Code: -32000, Message: "too many in-flight requests"})
					cancel()
					if err != nil {
						return
					}
				}
			}
			continue
		}
		if len(env.ID) > 0 {
			key := pluginproto.RequestKey(env.ID)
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

func (c *RPCConn) dispatch(ctx context.Context, env rpcEnvelope) {
	c.mu.Lock()
	h := c.handlers[env.Method]
	c.mu.Unlock()

	if h == nil {
		if len(env.ID) > 0 {
			c.sendResponse(c.life, env.ID, nil, &RPCError{Code: RPCMethodNotFound, Message: "method not found: " + env.Method})
		}
		return
	}
	ctx, request := vmtrace.Begin(ctx, env.Method, vmtrace.SidecarRPC)
	completed := false
	var err error
	defer request.EndOnReturn(&completed, &err)
	res, err := h(ctx, env.Params)
	if len(env.ID) > 0 {
		if err == nil {
			err = c.sendResponse(c.life, env.ID, res, nil)
		} else {
			// Keep the handler's JSON-RPC code and trace the original failure.
			var rpcErr *RPCError
			if !errors.As(err, &rpcErr) {
				rpcErr = &RPCError{Code: -32000, Message: err.Error()}
			}
			c.sendResponse(c.life, env.ID, nil, rpcErr)
		}
	}
	completed = true
}

func (c *RPCConn) sendResponse(ctx context.Context, id json.RawMessage, result any, rpcErr *RPCError) error {
	env := rpcEnvelope{
		JSONRPC: "2.0",
		ID:      id,
		Error:   rpcErr,
	}
	var resultErr error
	if rpcErr == nil {
		if result == nil {
			env.Result = json.RawMessage("null")
		} else {
			// Still send the envelope on failure, but report it to the trace.
			env.Result, resultErr = json.Marshal(result)
		}
	}
	b, err := json.Marshal(env)
	if err != nil {
		return err
	}
	if len(b) > MaxRPCFrameBytes {
		resultErr = errors.New("RPC response exceeds frame limit")
		env.Result = nil
		env.Error = &RPCError{Code: -32000, Message: resultErr.Error()}
		b, err = json.Marshal(env)
		if err != nil || len(b) > MaxRPCFrameBytes {
			return resultErr
		}
	}
	if err := c.enqueue(ctx, b); err != nil {
		return err
	}
	return resultErr
}

// Close closes the RPC connection and fails all pending outbound calls.
func (c *RPCConn) Close() {
	c.closeOnce.Do(func() {
		if c.stop != nil {
			c.stop()
		}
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
