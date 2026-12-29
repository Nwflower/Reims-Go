package coreipc

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net"
	"sync"
)

const (
	maxConcurrentHandlers = 32
	maxRequests           = 256
	maxControl            = 512
	maxQueuedBytes        = 64 << 20
	smallResponse         = 4096
	maxEventBurst         = 2
)

var (
	ErrClosed = errors.New("coreipc: connection closed")
	ErrBusy   = errors.New("coreipc: queue full")
)

type pendingCall struct {
	want  Kind
	reply chan frame
}

type Conn struct {
	raw             net.Conn
	peer            Peer
	ctx             context.Context
	cancel          context.CancelFunc
	once            sync.Once
	wg              sync.WaitGroup
	handle          func(context.Context, *Conn, string, json.RawMessage) (any, error)
	onEvent         func(context.Context, string, json.RawMessage)
	handlerContexts [maxReentrantDepth + 1]context.Context

	// No I/O, callback, JSON codec or blocking channel operation under mu.
	mu               sync.Mutex
	nextID           uint64
	pending          map[uint64]pendingCall
	running          map[uint64]context.CancelFunc
	workers          int
	reentrantWorkers int
	backlog          []request
	requestBytes     int

	wake                     chan struct{}
	control, replies, normal []frame
	eventBurst               int
	lastWasReply             bool
	normalBytes              int
	outgoing, incoming       eventQueue
	eventWake                chan struct{}
	resync                   bool
}

func newConn(raw net.Conn, cfg Config, peer Peer) *Conn {
	ctx, cancel := context.WithCancel(context.Background())
	c := &Conn{
		raw: raw, peer: peer, ctx: ctx, cancel: cancel,
		handle: cfg.Handle, onEvent: cfg.OnEvent,
		pending:   make(map[uint64]pendingCall),
		running:   make(map[uint64]context.CancelFunc),
		wake:      make(chan struct{}, 1),
		eventWake: make(chan struct{}, 1),
	}
	if c.handle != nil {
		for depth := range c.handlerContexts {
			c.handlerContexts[depth] = context.WithValue(ctx, handlerKey{c}, uint16(depth))
		}
	}
	c.wg.Add(2)
	if c.onEvent != nil {
		c.wg.Add(1)
		go c.eventLoop()
	}
	go c.readLoop()
	go c.writeLoop()
	return c
}

func (c *Conn) Peer() Peer              { return c.peer }
func (c *Conn) Closed() <-chan struct{} { return c.ctx.Done() }

// Close is safe inside a callback. Wait may be called outside callbacks to
// join both I/O loops and all cooperative handlers.
func (c *Conn) Close() error {
	var err error
	c.once.Do(func() {
		c.cancel()
		err = c.raw.Close()
		c.mu.Lock()
		c.pending = nil
		c.running = nil
		for _, r := range c.backlog {
			c.requestBytes -= r.size
		}
		c.control, c.replies, c.normal, c.backlog = nil, nil, nil, nil
		c.normalBytes = 0
		c.incoming, c.outgoing = nil, nil
		c.mu.Unlock()
	})
	return err
}

func (c *Conn) Wait() { c.wg.Wait() }

// Named payloads contain a uint16 name length, name and JSON value. Parsing
// the envelope never requires decoding a large JSON document on the reader.
func named(name string, value any, limit int) ([]byte, error) {
	if len(name) == 0 || len(name) > 65535 {
		return nil, ErrProtocol
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	if 2+len(name)+len(data) > limit {
		return nil, ErrTooLarge
	}
	b := make([]byte, 2+len(name)+len(data))
	binary.BigEndian.PutUint16(b, uint16(len(name)))
	copy(b[2:], name)
	copy(b[2+len(name):], data)
	return b, nil
}

func split(b []byte) (string, json.RawMessage, bool) {
	if len(b) < 2 {
		return "", nil, false
	}
	end := 2 + int(binary.BigEndian.Uint16(b))
	if end == 2 || end >= len(b) {
		return "", nil, false
	}
	return string(b[2:end]), b[end:], true
}

// Call must receive the handler context (or a child of it) for synchronous
// calls back to the same peer. This preserves cancellation and callback depth.
func (c *Conn) Call(ctx context.Context, method string, params, result any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.ctx.Err() != nil {
		return ErrClosed
	}
	var flags uint16
	if depth, ok := ctx.Value(handlerKey{c}).(uint16); ok {
		if depth >= maxReentrantDepth {
			return ErrReentrantDepth
		}
		flags = FlagReentrant | (depth+1)<<depthShift
	}
	body, err := named(method, params, MaxFrameBytes)
	if err != nil {
		return err
	}
	return c.exchange(ctx, frame{kind: Req, flags: flags, body: body}, Resp, result)
}

func (c *Conn) Ping(ctx context.Context) error {
	return c.exchange(ctx, frame{kind: Ping}, Pong, nil)
}

func (c *Conn) exchange(ctx context.Context, f frame, want Kind, result any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	reply := make(chan frame, 1)
	c.mu.Lock()
	if c.ctx.Err() != nil {
		c.mu.Unlock()
		return ErrClosed
	}
	c.nextID++
	f.id = c.nextID
	if len(c.pending) >= maxRequests || !c.enqueue(f) {
		c.mu.Unlock()
		return ErrBusy
	}
	c.pending[f.id] = pendingCall{want, reply}
	c.mu.Unlock()

	select {
	case <-c.Closed():
		return ErrClosed
	case <-ctx.Done():
		c.mu.Lock()
		_, pending := c.pending[f.id]
		delete(c.pending, f.id)
		ok := !pending || f.kind != Req || c.enqueue(frame{kind: Cancel, id: f.id})
		c.mu.Unlock()
		if !ok {
			c.Close()
		}
		return ctx.Err()
	case r := <-reply:
		if r.flags&failed != 0 {
			return decodeError(r.body)
		}
		if result != nil {
			return json.Unmarshal(r.body, result)
		}
		return nil
	}
}

func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// enqueue requires mu. A saturated mandatory control/response queue fails
// the session closed instead of blocking the reader or losing a cancellation.
func (c *Conn) enqueue(f frame) bool {
	if c.ctx.Err() != nil {
		return false
	}
	if f.kind == Req || f.kind == Resp && len(f.body) > smallResponse {
		if len(c.normal) >= maxRequests || c.normalBytes+len(f.body) > maxQueuedBytes {
			return false
		}
		c.normal = append(c.normal, f)
		c.normalBytes += len(f.body)
	} else if f.kind == Resp {
		if len(c.replies) >= maxControl {
			return false
		}
		c.replies = append(c.replies, f)
	} else {
		if len(c.control) >= maxControl {
			return false
		}
		c.control = append(c.control, f)
	}
	signal(c.wake)
	return true
}

func shift[S ~[]T, T any](q *S) T {
	first := (*q)[0]
	var zero T
	(*q)[0] = zero
	*q = (*q)[1:]
	return first
}

func (c *Conn) nextFrame(bulk *frame) (frame, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ctx.Err() != nil {
		return frame{}, false
	}
	if len(c.control) > 0 {
		return shift(&c.control), true
	}
	// Skip canceled requests before deciding whether an RPC turn is due.
	for {
		if bulk.kind == 0 {
			if len(c.normal) == 0 {
				break
			}
			*bulk = shift(&c.normal)
			c.normalBytes -= len(bulk.body)
		}
		// A high priority cancellation may have overtaken an unsent request
		// or interrupted one between fragments. Never resume it in either case.
		if _, ok := c.pending[bulk.id]; bulk.kind != Req || ok {
			break
		}
		*bulk = frame{}
	}
	// One short reply can pass between normal fragments. After the event
	// quota, a waiting normal fragment always gets the next non-control turn.
	if len(c.replies) > 0 && !c.lastWasReply && c.eventBurst < maxEventBurst {
		c.lastWasReply = true
		return shift(&c.replies), true
	}
	if len(c.outgoing) > 0 && (c.eventBurst < maxEventBurst || bulk.kind == 0 && len(c.replies) == 0) {
		c.eventBurst = min(c.eventBurst+1, maxEventBurst)
		return frame{kind: Event, body: shift(&c.outgoing).body}, true
	}
	if bulk.kind == 0 && len(c.replies) == 0 {
		return frame{}, false
	}
	c.eventBurst = 0
	if bulk.kind == 0 {
		c.lastWasReply = true
		return shift(&c.replies), true
	}
	c.lastWasReply = false
	f := *bulk
	if len(f.body) > fragmentBytes {
		f.body = f.body[:fragmentBytes]
		f.flags |= more
		bulk.body = bulk.body[fragmentBytes:]
		bulk.flags |= continuation
	} else {
		*bulk = frame{}
	}
	return f, true
}

func (c *Conn) dispatch(f frame) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ctx.Err() != nil {
		return false
	}
	switch f.kind {
	case Ping:
		return c.enqueue(frame{kind: Pong, id: f.id})
	case Pong, Resp:
		p, ok := c.pending[f.id]
		if !ok { // late reply after local cancellation
			return true
		}
		if p.want != f.kind {
			return false
		}
		delete(c.pending, f.id)
		p.reply <- f
	case Cancel:
		c.cancelRequest(f.id)
	case Req:
		return c.schedule(f)
	case Event:
		name, _, ok := split(f.body)
		if !ok {
			return false
		}
		if c.onEvent != nil {
			if !c.incoming.push(name, f.body) {
				c.resync = true
			}
			signal(c.eventWake)
		}
	}
	return true
}
