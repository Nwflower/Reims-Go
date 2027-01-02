package coreipc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func receive[T any](t testing.TB, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(10 * time.Second):
		t.Fatal("timed out")
		panic("unreachable")
	}
}

func join(t testing.TB, a, b *Conn) {
	t.Cleanup(func() {
		a.Close()
		b.Close()
		done := make(chan struct{})
		go func() { a.Wait(); b.Wait(); close(done) }()
		receive(t, done)
	})
}

func pair(t testing.TB, core, ui Config) (*Conn, *Conn) {
	t.Helper()
	core.Token.Generate()
	ui.Token = core.Token
	core.Role, ui.Role = "core", "ui"
	core.Expected = Peer{Role: "ui", PID: os.Getpid()}
	ui.Expected = Peer{Role: "core", PID: os.Getpid()}
	l, err := core.Listen()
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	type result struct {
		c   *Conn
		err error
	}
	accepted := make(chan result, 1)
	go func() { c, err := l.Accept(); accepted <- result{c, err} }()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	client, err := ui.Dial(ctx, l.Endpoint())
	if err != nil {
		t.Fatal(err)
	}
	server := receive(t, accepted)
	if server.err != nil {
		client.Close()
		t.Fatal(server.err)
	}
	join(t, server.c, client)
	if server.c.Peer().Role != "ui" || client.Peer().Role != "core" {
		t.Fatal("peer role")
	}
	if runtime.GOOS == "windows" && server.c.Peer().CreateTime100ns <= 0 {
		t.Fatal("missing creation time")
	}
	return server.c, client
}

func echo(_ context.Context, _ *Conn, _ string, p json.RawMessage) (any, error) { return p, nil }

func TestReentrant(t *testing.T) {
	dialog := make(chan struct{})
	release := make(chan struct{})
	core := Config{Handle: func(ctx context.Context, c *Conn, method string, p json.RawMessage) (any, error) {
		if method != "PickProjectDir" {
			return p, nil
		}
		var dir string
		err := c.Call(ctx, "ui/dialog.openDirectory", nil, &dir)
		return dir, err
	}}
	ui := Config{Handle: func(ctx context.Context, _ *Conn, method string, _ json.RawMessage) (any, error) {
		if method != "ui/dialog.openDirectory" {
			return nil, errors.New("unexpected method")
		}
		close(dialog)
		select {
		case <-release:
			return "/project", nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}}
	_, client := pair(t, core, ui)
	done := make(chan error, 1)
	go func() {
		var dir string
		err := client.Call(t.Context(), "PickProjectDir", nil, &dir)
		if err == nil && dir != "/project" {
			err = fmt.Errorf("bad result %q", dir)
		}
		done <- err
	}()
	receive(t, dialog)
	calls := parallelCalls(t.Context(), client, 20)
	checkCalls(t, calls, 20)
	close(release)
	if err := receive(t, done); err != nil {
		t.Fatal(err)
	}
}

func parallelCalls(ctx context.Context, c *Conn, n int) <-chan error {
	results := make(chan error, n)
	for i := range n {
		go func() {
			var result int
			err := c.Call(ctx, "echo", i, &result)
			if err == nil && result != i {
				err = fmt.Errorf("reply %d for %d", result, i)
			}
			results <- err
		}()
	}
	return results
}

func checkCalls(t *testing.T, results <-chan error, n int) {
	t.Helper()
	for range n {
		if err := receive(t, results); err != nil {
			t.Fatal(err)
		}
	}
}

// Hold the first data fragment and then its continuation, without blocking
// control writes in between. This makes scheduling assertions deterministic.
type gatedConn struct {
	net.Conn
	gates   [2]chan struct{}
	entered [2]chan struct{}
	count   int
}

func (g *gatedConn) Write(b []byte) (int, error) {
	if len(b) > fragmentBytes && g.count < len(g.gates) {
		i := g.count
		g.count++
		close(g.entered[i])
		<-g.gates[i]
	}
	return g.Conn.Write(b)
}

func TestBulkPriority(t *testing.T) {
	a, b := net.Pipe()
	g := &gatedConn{Conn: a}
	for i := range g.gates {
		g.gates[i] = make(chan struct{}, 1)
		g.entered[i] = make(chan struct{})
	}
	started, canceled := make(chan struct{}), make(chan struct{})
	cfg := Config{Handle: func(ctx context.Context, _ *Conn, method string, p json.RawMessage) (any, error) {
		if method == "wait" {
			close(started)
			<-ctx.Done()
			close(canceled)
			return nil, ctx.Err()
		}
		return p, nil
	}}
	ui, core := newConn(g, Config{}, Peer{}), newConn(b, cfg, Peer{})
	join(t, ui, core)
	defer func() {
		for _, ch := range g.gates {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
	}()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stopped := make(chan error, 1)
	go func() { stopped <- ui.Call(ctx, "wait", nil, nil) }()
	receive(t, started)
	payload := bytes.Repeat([]byte{0, 1, 2, 255}, 2<<20)
	bulk := make(chan error, 1)
	go func() {
		var got []byte
		err := ui.Call(t.Context(), "bulk", payload, &got)
		if err == nil && !bytes.Equal(payload, got) {
			err = errors.New("8 MiB base64 corrupted")
		}
		bulk <- err
	}()
	receive(t, g.entered[0])
	calls := parallelCalls(t.Context(), ui, 100)
	cancel()
	if err := receive(t, stopped); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	ping := make(chan error, 1)
	go func() { ping <- ui.Ping(t.Context()) }()
	deadline := time.Now().Add(3 * time.Second)
	for {
		ui.mu.Lock()
		ready := len(ui.control) == 2 && len(ui.pending) == 102
		ui.mu.Unlock()
		if ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("100 calls, cancel and ping did not queue")
		}
		runtime.Gosched()
	}
	g.gates[0] <- struct{}{}
	receive(t, g.entered[1])
	receive(t, canceled)
	if err := receive(t, ping); err != nil {
		t.Fatal(err)
	}
	g.gates[1] <- struct{}{}
	checkCalls(t, calls, 100)
	if err := receive(t, bulk); err != nil {
		t.Fatal(err)
	}
}

func TestEventBackpressure(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	const name = "reims:state-changed"
	latest := make(chan int, 4)
	core, ui := pair(t, Config{}, Config{OnEvent: func(ctx context.Context, n string, data json.RawMessage) {
		var value int
		if err := json.Unmarshal(data, &value); err != nil || n != name {
			t.Error("invalid event")
			return
		}
		if value == 0 {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return
			}
			return
		}
		latest <- value
	}})
	if err := core.Emit(name, 0); err != nil {
		t.Fatal(err)
	}
	receive(t, started)
	sent := make(chan error, 1)
	go func() {
		for i := 1; i <= 1000; i++ {
			if err := core.Emit(name, i); err != nil {
				sent <- err
				return
			}
		}
		sent <- nil
	}()
	if err := receive(t, sent); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		ui.mu.Lock()
		ready := len(ui.incoming) == 1 && bytes.HasSuffix(ui.incoming[0].body, []byte("1000"))
		ui.mu.Unlock()
		if ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("latest state did not arrive")
		}
		runtime.Gosched()
	}
	close(release)
	if value := receive(t, latest); value != 1000 || ui.NeedsResync() {
		t.Fatalf("latest %d", value)
	}
}

func TestDisconnectBothDirections(t *testing.T) {
	started, ended := make(chan struct{}, 2), make(chan struct{}, 2)
	cfg := Config{Handle: func(ctx context.Context, _ *Conn, _ string, _ json.RawMessage) (any, error) {
		started <- struct{}{}
		<-ctx.Done()
		ended <- struct{}{}
		return nil, ctx.Err()
	}}
	a, b := pair(t, cfg, cfg)
	results := make(chan error, 2)
	for _, c := range []*Conn{a, b} {
		go func() { results <- c.Call(t.Context(), "block", nil, nil) }()
	}
	receive(t, started)
	receive(t, started)
	start := time.Now()
	a.raw.Close()
	for range 2 {
		if err := receive(t, results); !errors.Is(err, ErrClosed) {
			t.Fatal(err)
		}
		receive(t, ended)
	}
	if elapsed := time.Since(start); elapsed >= 200*time.Millisecond {
		t.Fatalf("disconnect took %s", elapsed)
	} else {
		t.Logf("both directions canceled in %s", elapsed)
	}
}

func TestBoundedWorkers(t *testing.T) {
	var active, peak atomic.Int32
	release := make(chan struct{})
	var once sync.Once
	ready := make(chan struct{})
	_, client := pair(t, Config{Handle: func(ctx context.Context, _ *Conn, _ string, p json.RawMessage) (any, error) {
		n := active.Add(1)
		defer active.Add(-1)
		for old := peak.Load(); n > old && !peak.CompareAndSwap(old, n); old = peak.Load() {
		}
		if n == maxConcurrentHandlers {
			once.Do(func() { close(ready) })
		}
		select {
		case <-release:
			return p, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}}, Config{})
	results := parallelCalls(t.Context(), client, 100)
	receive(t, ready)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := client.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	close(release)
	checkCalls(t, results, 100)
	if peak.Load() != maxConcurrentHandlers {
		t.Fatal(peak.Load())
	}
}

func BenchmarkCoreIPCRoundTrip(b *testing.B) {
	_, client := pair(b, Config{Handle: echo}, Config{})
	ctx := b.Context()
	var result int
	b.ReportAllocs()
	for b.Loop() {
		if err := client.Call(ctx, "echo", 42, &result); err != nil || result != 42 {
			b.Fatal(result, err)
		}
	}
}
