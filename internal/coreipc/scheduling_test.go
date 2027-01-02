package coreipc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestReentrantFullDuplexSaturation(t *testing.T) {
	const calls = 2 * maxConcurrentHandlers
	const admitted = 2 * maxReentrantWorkers
	ready, callbacks := make(chan struct{}, calls), make(chan struct{}, calls)
	start, release := make(chan struct{}), make(chan struct{})
	cfg := Config{Handle: func(ctx context.Context, c *Conn, method string, _ json.RawMessage) (any, error) {
		if method == "callback" {
			callbacks <- struct{}{}
			select {
			case <-release:
				return nil, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		ready <- struct{}{}
		select {
		case <-start:
			return nil, c.Call(ctx, "callback", nil, nil)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}}
	a, b := pair(t, cfg, cfg)
	results := make(chan error, calls)
	var callers sync.WaitGroup
	begin := time.Now()
	for _, c := range []*Conn{a, b} {
		for range maxConcurrentHandlers {
			callers.Go(func() { results <- c.Call(t.Context(), "outer", nil, nil) })
		}
	}
	// Neither side can make an inner call until both pools are completely
	// occupied. No call has a timeout. Only observed Busy replies open the gate.
	for range calls {
		receive(t, ready)
	}
	close(start)
	for range admitted {
		receive(t, callbacks)
	}
	for range calls - admitted {
		if err := receive(t, results); !errors.Is(err, ErrBusy) {
			t.Fatalf("overflow returned %v", err)
		}
	}
	close(release)
	checkCalls(t, results, admitted)
	callers.Wait()
	elapsed := time.Since(begin)
	for _, c := range []*Conn{a, b} {
		c.mu.Lock()
		idle := c.workers == 0 && c.reentrantWorkers == 0 && len(c.pending) == 0 &&
			len(c.running) == 0 && len(c.backlog) == 0 && c.requestBytes == 0
		c.mu.Unlock()
		if !idle {
			t.Fatal("worker, call or budget remained after final reply")
		}
	}
	// pair's cleanup also joins both I/O loops and all workers via Conn.Wait.
	t.Logf("%d success, %d busy in %s", admitted, calls-admitted, elapsed)
	if elapsed >= 500*time.Millisecond {
		t.Fatal("full duplex callback latency exceeded 500ms")
	}
}

func TestReentrantDepthAndFragments(t *testing.T) {
	var count atomic.Int32
	value := strings.Repeat("r", fragmentBytes+1)
	cfg := Config{Handle: func(ctx context.Context, c *Conn, _ string, _ json.RawMessage) (any, error) {
		count.Add(1)
		child, cancel := context.WithCancel(ctx)
		defer cancel()
		return nil, c.Call(child, "again", value, nil)
	}}
	a, _ := pair(t, cfg, cfg)
	if err := a.Call(t.Context(), "first", nil, nil); !errors.Is(err, ErrReentrantDepth) ||
		count.Load() != maxReentrantDepth+1 {
		t.Fatal(count.Load(), err)
	}
	for _, flags := range []uint16{FlagReentrant, 1 << depthShift, FlagReentrant | (maxReentrantDepth+1)<<depthShift} {
		if (FrameHeader{magic, Version, Req, flags, 1, 1}).valid() {
			t.Fatalf("accepted invalid request flags %#x", flags)
		}
	}
	flags := uint16(FlagReentrant | 1<<depthShift)
	if (FrameHeader{magic, Version, Resp, flags, 1, 1}).valid() {
		t.Fatal("accepted reentrant response")
	}
	partial := frame{kind: Req, id: 1, flags: flags | more}
	if _, err := partial.assemble(frame{kind: Req, id: 1, flags: continuation}); !errors.Is(err, ErrProtocol) {
		t.Fatal("accepted mismatched fragment depth")
	}
}

func TestRemoteErrorCodes(t *testing.T) {
	_, c := pair(t, Config{Handle: func(_ context.Context, _ *Conn, method string, _ json.RawMessage) (any, error) {
		for _, entry := range errorCodes {
			if entry.code == method {
				return nil, fmt.Errorf("wrapped: %w", entry.err)
			}
		}
		return nil, errors.New(ErrBusy.Error())
	}}, Config{})
	for _, entry := range errorCodes {
		err := c.Call(t.Context(), entry.code, nil, nil)
		if !errors.Is(err, entry.err) || err.Error() != "wrapped: "+entry.err.Error() {
			t.Fatal(entry.code, err)
		}
	}
	if err := c.Call(t.Context(), "text", nil, nil); err == nil || errors.Is(err, ErrBusy) {
		t.Fatal("error identity inferred from message", err)
	}
	_, empty := pair(t, Config{}, Config{})
	if err := empty.Call(t.Context(), "missing", nil, nil); !errors.Is(err, ErrMethodNotFound) {
		t.Fatal(err)
	}
}

func TestCancelQueuedRequestBudget(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	if err := b.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	c := newConn(a, Config{Handle: func(ctx context.Context, _ *Conn, _ string, _ json.RawMessage) (any, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}}, Peer{})
	defer func() { c.Close(); c.Wait() }()
	body := []byte("\x00\x01a0")
	const queuedID = maxConcurrentHandlers + 2
	large := bytes.Repeat([]byte(" "), 8<<20)
	copy(large, body)
	for id := uint64(1); id <= maxRequests; id++ {
		data := body
		if id == queuedID {
			data = large
		}
		if !c.dispatch(frame{kind: Req, id: id, body: data}) {
			t.Fatal(id)
		}
	}
	extra := frame{kind: Req, id: maxRequests + 1, body: body}
	if !c.dispatch(extra) {
		t.Fatal("overflow closed connection")
	}
	reply, err := readFrame(b)
	if err != nil || reply.id != extra.id || reply.flags != failed || !errors.Is(decodeError(reply.body), ErrBusy) {
		t.Fatal("missing backlog rejection", err)
	}
	c.mu.Lock()
	before := c.requestBytes
	c.mu.Unlock()
	if !c.dispatch(frame{kind: Cancel, id: queuedID}) {
		t.Fatal("cancel failed")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.running[queuedID] != nil || len(c.backlog) != maxRequests-maxConcurrentHandlers-1 ||
		c.backlog[1].id != queuedID+1 || before-c.requestBytes != len(large) {
		t.Fatal("queued request retained or order changed", before, c.requestBytes)
	}
}

func TestEventQuota(t *testing.T) {
	c := &Conn{ctx: t.Context(), pending: map[uint64]pendingCall{1: {}, 2: {}}}
	c.normal = []frame{{kind: Req, id: 1}, {kind: Req, id: 2}}
	c.outgoing = make(eventQueue, 8)
	var bulk frame
	for _, want := range []Kind{Event, Event, Cancel, Req, Event, Event, Req} {
		if want == Cancel {
			c.control = append(c.control, frame{kind: Cancel, id: 3})
		}
		if f, ok := c.nextFrame(&bulk); !ok || f.kind != want {
			t.Fatalf("got %v want %v", f.kind, want)
		}
	}
}

func TestEventFloodRPC(t *testing.T) {
	_, c := pair(t, Config{Handle: echo}, Config{})
	stop, ready := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				done <- nil
				return
			default:
			}
			if err := c.Emit(strconv.Itoa(i), i); err != nil && !errors.Is(err, ErrBusy) {
				done <- err
				return
			}
			if i == maxEvents {
				close(ready)
			}
		}
	}()
	defer func() {
		close(stop)
		if err := receive(t, done); err != nil {
			t.Error(err)
		}
	}()
	receive(t, ready)
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	start := time.Now()
	for i := range 20 {
		var value int
		if err := c.Call(ctx, "echo", i, &value); err != nil || value != i {
			t.Fatal(i, value, err)
		}
	}
	elapsed := time.Since(start)
	t.Logf("20 calls under event flood in %s", elapsed)
	if elapsed >= 500*time.Millisecond {
		t.Fatal("RPC starved")
	}
}
