package coreipc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"testing"
)

func TestCancelPartialRequest(t *testing.T) {
	a, b := net.Pipe()
	ui := newConn(a, Config{}, Peer{})
	defer b.Close()
	defer func() { ui.Close(); ui.Wait() }()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- ui.Call(ctx, "abort", bytes.Repeat([]byte{1}, fragmentBytes*4), nil) }()
	// Block the writer in its first fragment before the caller cancels.
	var first [1]byte
	if _, err := b.Read(first[:]); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := receive(t, done); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	f, err := readFrame(io.MultiReader(bytes.NewReader(first[:]), b))
	if err != nil || f.flags != more {
		t.Fatal("first fragment", err)
	}
	var partial frame
	if _, err = partial.assemble(f); err != nil {
		t.Fatal(err)
	}
	next, err := readFrame(b)
	if err != nil || next.kind != Cancel || next.id != f.id {
		t.Fatal("missing cancel", err)
	}
	if _, err = partial.assemble(next); err != nil || partial.body != nil {
		t.Fatal("partial retained", err)
	}
	go func() { done <- ui.Ping(t.Context()) }()
	ping, err := readFrame(b)
	if err != nil || ping.kind != Ping {
		t.Fatal("canceled request resumed", err)
	}
	var header [headerBytes]byte
	FrameHeader{magic, Version, Pong, 0, ping.id, 0}.encode(header[:])
	if _, err = b.Write(header[:]); err != nil {
		t.Fatal(err)
	}
	if err = receive(t, done); err != nil {
		t.Fatal(err)
	}
}

func TestEventOverflow(t *testing.T) {
	a, b := net.Pipe()
	waiting := make(chan struct{})
	c := newConn(a, Config{OnEvent: func(ctx context.Context, _ string, _ json.RawMessage) {
		close(waiting)
		<-ctx.Done()
	}}, Peer{})
	defer b.Close()
	defer func() { c.Close(); c.Wait() }()
	if err := c.Emit("first", 0); err != nil {
		t.Fatal(err)
	}
	// Hold the writer in the first frame while filling the outgoing queue.
	if _, err := b.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	if !c.dispatch(frame{kind: Event, body: []byte("\x00\x01a0")}) {
		t.Fatal("first event rejected")
	}
	receive(t, waiting)
	for i := 0; i <= maxEvents; i++ {
		name := fmt.Sprint(i)
		err := c.Emit(name, i)
		if (i < maxEvents && err != nil) || (i == maxEvents && !errors.Is(err, ErrBusy)) {
			t.Fatal(i, err)
		}
		body, err := named(name, i, fragmentBytes)
		if err != nil || !c.dispatch(frame{kind: Event, body: body}) {
			t.Fatal("inbound overflow blocked")
		}
	}
	if !c.NeedsResync() || c.NeedsResync() {
		t.Fatal("overflow indication was not consumed once")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, q := range []eventQueue{c.outgoing, c.incoming} {
		if len(q) != maxEvents || q[0].name != "1" || q[maxEvents-1].name != fmt.Sprint(maxEvents) {
			t.Fatal("eviction policy")
		}
	}
}

func TestPanicAndHandlerError(t *testing.T) {
	_, client := pair(t, Config{Handle: func(_ context.Context, _ *Conn, method string, p json.RawMessage) (any, error) {
		switch method {
		case "panic":
			panic("private details")
		case "failed":
			return nil, errors.New("unavailable")
		case "invalid":
			return make(chan int), nil
		}
		return p, nil
	}}, Config{})
	for method, want := range map[string]string{"panic": "coreipc: handler panic", "failed": "unavailable", "invalid": "coreipc: cannot encode reply"} {
		if err := client.Call(t.Context(), method, nil, nil); err == nil || err.Error() != want {
			t.Fatal(method, err)
		}
	}
	checkCalls(t, parallelCalls(t.Context(), client, 1), 1)
}
