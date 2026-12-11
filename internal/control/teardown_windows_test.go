//go:build windows

package control

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Microsoft/go-winio"
)

func TestCloseHandlesAcceptedConnNotYetRegistered(t *testing.T) {
	pipe := fmt.Sprintf(`\\.\pipe\reims-go-control-accept-race-%d`, time.Now().UnixNano())
	accepted := make(chan struct{})
	releaseAccept := make(chan struct{})
	var handlerCalled atomic.Bool

	server, err := listenWithOptions(pipe, func(ctx context.Context, pluginID, channel string, message json.RawMessage) (json.RawMessage, error) {
		handlerCalled.Store(true)
		return json.RawMessage(`{"ok":true}`), nil
	}, Options{}, func() {
		close(accepted)
		<-releaseAccept
	})
	if err != nil {
		t.Fatal(err)
	}

	dialCtx, dialCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer dialCancel()
	conn, err := winio.DialPipeContext(dialCtx, pipe)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	select {
	case <-accepted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Accept to return")
	}

	closeDone := make(chan error, 1)
	go func() {
		closeDone <- server.Close()
	}()

	// Let Close() enter closeListener/acceptWG.Wait before releasing acceptLoop.
	time.Sleep(40 * time.Millisecond)
	close(releaseAccept)

	select {
	case err := <-closeDone:
		if err != nil {
			t.Fatalf("Close returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Server.Close hung while an accepted connection raced registration")
	}
	if handlerCalled.Load() {
		t.Fatal("handler must not execute for a connection accepted during Close")
	}
	// Double Close must remain safe and idempotent.
	if err := server.Close(); err != nil {
		t.Fatalf("second Close returned error: %v", err)
	}
}

func TestDrainAndCloseWakeIdleConnectionPromptly(t *testing.T) {
	pipe := fmt.Sprintf(`\\.\pipe\reims-go-control-idle-%d`, time.Now().UnixNano())
	server, err := ListenWithOptions(pipe, func(ctx context.Context, pluginID, channel string, message json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"ok":true}`), nil
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}

	dialCtx, dialCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer dialCancel()
	idleConn, err := winio.DialPipeContext(dialCtx, pipe)
	if err != nil {
		t.Fatal(err)
	}
	defer idleConn.Close()

	// Wait briefly so serveConn is parked in scanner.Scan() on the idle pipe.
	time.Sleep(40 * time.Millisecond)

	drainCtx, drainCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer drainCancel()
	start := time.Now()
	if err := server.Drain(drainCtx); err != nil {
		t.Fatalf("Drain failed with idle connection: %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Drain took too long (%v) with only an idle connection", elapsed)
	}
}

func TestDrainFinishesAcceptedHandlerAndRejectsNewRequests(t *testing.T) {
	pipe := fmt.Sprintf(`\\.\pipe\reims-go-control-drain-%d`, time.Now().UnixNano())
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	ended := make(chan []Target, 1)

	server, err := ListenWithOptions(pipe, func(ctx context.Context, pluginID, channel string, message json.RawMessage) (json.RawMessage, error) {
		n := calls.Add(1)
		if n == 1 {
			close(started)
			select {
			case <-release:
				return json.RawMessage(`{"done":1}`), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return json.RawMessage(`{"unexpected":true}`), nil
	}, Options{
		OnSessionEnd: func(session string, targets []Target) {
			ended <- targets
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	dialCtx, dialCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer dialCancel()
	conn, err := winio.DialPipeContext(dialCtx, pipe)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	enc := json.NewEncoder(conn)
	if err := enc.Encode(Request{
		PluginID:  "p",
		Channel:   "mcp",
		Message:   json.RawMessage(`{"op":"first"}`),
		RequestID: json.RawMessage("1"),
	}); err != nil {
		t.Fatal(err)
	}

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("first handler did not start")
	}

	drainDone := make(chan error, 1)
	go func() {
		drainCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		drainDone <- server.Drain(drainCtx)
	}()

	// Give Drain time to enter closing state and set the read deadline.
	time.Sleep(50 * time.Millisecond)

	// Attempt to send a second request on the already-open connection; it must
	// never invoke the handler (either read loop already stopped or it receives
	// ErrHostShuttingDown).
	_ = enc.Encode(Request{
		PluginID:  "p",
		Channel:   "mcp",
		Message:   json.RawMessage(`{"op":"second"}`),
		RequestID: json.RawMessage("2"),
	})

	// Allow the first already-accepted handler to complete cleanly.
	close(release)

	sc := bufio.NewScanner(conn)
	gotFirst := false
	for sc.Scan() {
		var resp Response
		if err := json.Unmarshal(sc.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal response: %v", err)
		}
		switch string(resp.RequestID) {
		case "1":
			if resp.Error != "" || string(resp.Message) != `{"done":1}` {
				t.Fatalf("unexpected first response: %+v", resp)
			}
			gotFirst = true
		case "2":
			if resp.Error != ErrHostShuttingDown.Error() {
				t.Fatalf("second request error = %q, want %q", resp.Error, ErrHostShuttingDown.Error())
			}
		}
	}
	if !gotFirst {
		t.Fatal("already-accepted first handler response was lost during Drain")
	}

	select {
	case err := <-drainDone:
		if err != nil {
			t.Fatalf("Drain returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Drain did not finish after accepted handler completed")
	}

	if got := calls.Load(); got != 1 {
		t.Fatalf("handler call count = %d, want 1", got)
	}
	select {
	case targets := <-ended:
		if len(targets) != 1 || targets[0] != (Target{PluginID: "p", Channel: "mcp"}) {
			t.Fatalf("OnSessionEnd targets = %+v", targets)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("OnSessionEnd did not fire after Drain")
	}
}

func TestDrainEscalatesToCloseOnTimeout(t *testing.T) {
	pipe := fmt.Sprintf(`\\.\pipe\reims-go-control-timeout-%d`, time.Now().UnixNano())
	started := make(chan struct{})
	canceled := make(chan struct{})

	server, err := ListenWithOptions(pipe, func(ctx context.Context, pluginID, channel string, message json.RawMessage) (json.RawMessage, error) {
		close(started)
		<-ctx.Done()
		close(canceled)
		return nil, ctx.Err()
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}

	dialCtx, dialCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer dialCancel()
	conn, err := winio.DialPipeContext(dialCtx, pipe)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	if err := json.NewEncoder(conn).Encode(Request{
		PluginID:  "p",
		Channel:   "mcp",
		Message:   json.RawMessage(`{"op":"hang"}`),
		RequestID: json.RawMessage("1"),
	}); err != nil {
		t.Fatal(err)
	}

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("handler did not start")
	}

	drainCtx, drainCancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer drainCancel()
	if err := server.Drain(drainCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Drain err = %v, want context.DeadlineExceeded", err)
	}
	select {
	case <-canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("timed-out Drain did not cancel stuck handler")
	}
}
