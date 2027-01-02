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

	server, err := listenWithHooks(pipe, func(ctx context.Context, pluginID, channel string, message json.RawMessage) (json.RawMessage, error) {
		handlerCalled.Store(true)
		return json.RawMessage(`{"ok":true}`), nil
	}, Options{}, serverHooks{
		afterAccept: func() {
			close(accepted)
			<-releaseAccept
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
	started := make(chan string, 1)
	closed := make(chan string, 1)
	server, err := ListenWithOptions(pipe, func(ctx context.Context, pluginID, channel string, message json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"ok":true}`), nil
	}, Options{
		OnSessionStart: func(session string) { started <- session },
		OnSessionClose: func(session string) { closed <- session },
	})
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

	var sid string
	select {
	case sid = <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("OnSessionStart did not fire for idle connection")
	}

	drainCtx, drainCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer drainCancel()
	start := time.Now()
	if err := server.Drain(drainCtx); err != nil {
		t.Fatalf("Drain failed with idle connection: %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Drain took too long (%v) with only an idle connection", elapsed)
	}
	select {
	case got := <-closed:
		if got != sid {
			t.Fatalf("OnSessionClose session = %q, want %q", got, sid)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("OnSessionClose did not fire for 0-request idle connection")
	}
}

// TestDrainRejectsAlreadyReadRequestWithHostShuttingDown verifies that a
// follow-up request already read by the server after Drain marks closing=true
// receives an explicit ErrHostShuttingDown error frame, while the previously
// accepted handler still completes cleanly.
func TestDrainRejectsAlreadyReadRequestWithHostShuttingDown(t *testing.T) {
	pipe := fmt.Sprintf(`\\.\pipe\reims-go-control-drain-read-%d`, time.Now().UnixNano())
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	drainClosing := make(chan struct{})
	releaseDrainSweep := make(chan struct{})
	var calls atomic.Int32
	ended := make(chan []Target, 1)

	server, err := listenWithHooks(pipe, func(ctx context.Context, pluginID, channel string, message json.RawMessage) (json.RawMessage, error) {
		if calls.Add(1) == 1 {
			close(firstStarted)
			select {
			case <-releaseFirst:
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
	}, serverHooks{
		afterDrainClosing: func() {
			close(drainClosing)
			<-releaseDrainSweep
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
		PluginID:  HostPluginID,
		Channel:   ChannelAutoInstall,
		Message:   json.RawMessage(`{"op":"first"}`),
		RequestID: json.RawMessage("1"),
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-firstStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("first handler did not start")
	}

	drainDone := make(chan error, 1)
	go func() {
		drainCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		drainDone <- server.Drain(drainCtx)
	}()

	select {
	case <-drainClosing:
	case <-time.After(3 * time.Second):
		t.Fatal("Drain did not enter closing state")
	}

	// Send request #2 while s.closing=true and before Drain sets the read deadline,
	// guaranteeing serveConn reads request #2 and must reply with ErrHostShuttingDown.
	if err := enc.Encode(Request{
		PluginID:  HostPluginID,
		Channel:   ChannelAutoInstall,
		Message:   json.RawMessage(`{"op":"second"}`),
		RequestID: json.RawMessage("2"),
	}); err != nil {
		t.Fatal(err)
	}

	sc := bufio.NewScanner(conn)
	if !sc.Scan() {
		t.Fatalf("expected ErrHostShuttingDown frame for request 2, got err=%v", sc.Err())
	}
	var resp2 Response
	if err := json.Unmarshal(sc.Bytes(), &resp2); err != nil {
		t.Fatalf("unmarshal response 2: %v", err)
	}
	if string(resp2.RequestID) != "2" || resp2.Error != ErrHostShuttingDown.Error() {
		t.Fatalf("response 2 = %+v, want id=2 error=%q", resp2, ErrHostShuttingDown.Error())
	}

	close(releaseDrainSweep)
	close(releaseFirst)

	if !sc.Scan() {
		t.Fatalf("expected completion frame for accepted request 1, got err=%v", sc.Err())
	}
	var resp1 Response
	if err := json.Unmarshal(sc.Bytes(), &resp1); err != nil {
		t.Fatalf("unmarshal response 1: %v", err)
	}
	if string(resp1.RequestID) != "1" || resp1.Error != "" || string(resp1.Message) != `{"done":1}` {
		t.Fatalf("response 1 = %+v, want id=1 done=1", resp1)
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
		if len(targets) != 1 || targets[0] != (Target{PluginID: HostPluginID, Channel: ChannelAutoInstall}) {
			t.Fatalf("OnSessionEnd targets = %+v", targets)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("OnSessionEnd did not fire after Drain")
	}
}

// TestDrainClosesUnreadRequestsAfterReadLoopExits verifies that once Drain's
// read deadline has ended the server read loop, unread follow-up requests never
// invoke a handler and the client observes EOF after the in-flight response.
func TestDrainClosesUnreadRequestsAfterReadLoopExits(t *testing.T) {
	pipe := fmt.Sprintf(`\\.\pipe\reims-go-control-drain-eof-%d`, time.Now().UnixNano())
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var calls atomic.Int32

	server, err := ListenWithOptions(pipe, func(ctx context.Context, pluginID, channel string, message json.RawMessage) (json.RawMessage, error) {
		if calls.Add(1) == 1 {
			close(firstStarted)
			<-releaseFirst
			return json.RawMessage(`{"done":1}`), nil
		}
		return json.RawMessage(`{"unexpected":true}`), nil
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

	enc := json.NewEncoder(conn)
	if err := enc.Encode(Request{
		PluginID:  HostPluginID,
		Channel:   ChannelAutoInstall,
		Message:   json.RawMessage(`{"op":"first"}`),
		RequestID: json.RawMessage("1"),
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-firstStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("first handler did not start")
	}

	drainDone := make(chan error, 1)
	go func() {
		drainCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		drainDone <- server.Drain(drainCtx)
	}()

	// Wait for Drain to apply the read deadline and exit serveConn's read loop.
	time.Sleep(60 * time.Millisecond)
	_ = enc.Encode(Request{
		PluginID:  HostPluginID,
		Channel:   ChannelAutoInstall,
		Message:   json.RawMessage(`{"op":"unread"}`),
		RequestID: json.RawMessage("2"),
	})

	close(releaseFirst)

	sc := bufio.NewScanner(conn)
	if !sc.Scan() {
		t.Fatalf("expected response for accepted request 1, got err=%v", sc.Err())
	}
	var resp1 Response
	if err := json.Unmarshal(sc.Bytes(), &resp1); err != nil {
		t.Fatalf("unmarshal response 1: %v", err)
	}
	if string(resp1.RequestID) != "1" || resp1.Error != "" || string(resp1.Message) != `{"done":1}` {
		t.Fatalf("response 1 = %+v, want id=1 done=1", resp1)
	}
	// After the accepted response, the pipe must close (EOF / no unread reply).
	if sc.Scan() {
		t.Fatalf("unexpected extra response frame after read loop exited: %s", sc.Text())
	}
	select {
	case err := <-drainDone:
		if err != nil {
			t.Fatalf("Drain returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Drain did not complete")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("handler call count = %d, want 1", got)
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
		PluginID:  HostPluginID,
		Channel:   ChannelAutoInstall,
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
	_ = server.Close()
}

// TestDrainReturnsPromptlyWhenStuckHandlerIgnoresCancel verifies that even if a
// handler completely ignores context cancellation, Drain(ctx) force-closes the
// transport and returns context.DeadlineExceeded promptly rather than hanging
// desktop shutdown indefinitely.
func TestDrainReturnsPromptlyWhenStuckHandlerIgnoresCancel(t *testing.T) {
	pipe := fmt.Sprintf(`\\.\pipe\reims-go-control-stuck-%d`, time.Now().UnixNano())
	started := make(chan struct{})
	unblock := make(chan struct{})

	server, err := ListenWithOptions(pipe, func(ctx context.Context, pluginID, channel string, message json.RawMessage) (json.RawMessage, error) {
		close(started)
		<-unblock // deliberately ignores ctx.Done()
		return nil, errors.New("unblocked")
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
		PluginID:  HostPluginID,
		Channel:   ChannelAutoInstall,
		Message:   json.RawMessage(`{"op":"ignore-cancel"}`),
		RequestID: json.RawMessage("1"),
	}); err != nil {
		t.Fatal(err)
	}

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("stuck handler did not start")
	}

	start := time.Now()
	drainCtx, drainCancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer drainCancel()
	if err := server.Drain(drainCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Drain err = %v, want context.DeadlineExceeded", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Drain blocked for %v on handler ignoring cancel", elapsed)
	}
	// Release the stuck handler and ensure Close finishes cleanly afterwards.
	close(unblock)
	_ = server.Close()
}

// TestOnSessionStartBindsAtAcceptBeforeServeConn proves that OnSessionStart
// fires synchronously on the accept path before serveConn is even scheduled,
// so a generation bump occurring in the scheduling gap between Accept and
// serveConn cannot silently bind the old connection to the new generation.
func TestOnSessionStartBindsAtAcceptBeforeServeConn(t *testing.T) {
	pipe := fmt.Sprintf(`\\.\pipe\reims-go-control-accept-gen-%d`, time.Now().UnixNano())
	var currentGen atomic.Uint64
	currentGen.Store(1)

	boundGen := make(chan uint64, 1)
	serveEntered := make(chan struct{})
	releaseServe := make(chan struct{})
	seenGenInHandler := make(chan uint64, 1)
	var sessionGen atomic.Uint64

	server, err := listenWithHooks(pipe, func(ctx context.Context, pluginID, channel string, message json.RawMessage) (json.RawMessage, error) {
		seenGenInHandler <- sessionGen.Load()
		if sessionGen.Load() != currentGen.Load() {
			return nil, ErrHostNotReady
		}
		return json.RawMessage(`{"ok":true}`), nil
	}, Options{
		OnSessionStart: func(session string) {
			g := currentGen.Load()
			sessionGen.Store(g)
			boundGen <- g
		},
	}, serverHooks{
		beforeServeConn: func(session string) {
			close(serveEntered)
			<-releaseServe
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()

	dialCtx, dialCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer dialCancel()
	conn, err := winio.DialPipeContext(dialCtx, pipe)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	select {
	case g := <-boundGen:
		if g != 1 {
			t.Fatalf("OnSessionStart bound generation %d, want 1", g)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("OnSessionStart did not run on accept path")
	}
	select {
	case <-serveEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("serveConn did not start")
	}

	// Simulate a reload bumping the host generation BEFORE serveConn begins reading.
	currentGen.Store(2)
	close(releaseServe)

	if err := json.NewEncoder(conn).Encode(Request{
		PluginID:  HostPluginID,
		Channel:   ChannelAutoInstall,
		Message:   json.RawMessage(`{}`),
		RequestID: json.RawMessage("1"),
	}); err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(conn)
	if !sc.Scan() {
		t.Fatalf("expected ErrHostNotReady response, got err=%v", sc.Err())
	}
	var resp Response
	if err := json.Unmarshal(sc.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Error != ErrHostNotReady.Error() {
		t.Fatalf("response error = %q, want %q", resp.Error, ErrHostNotReady.Error())
	}
	if g := <-seenGenInHandler; g != 1 {
		t.Fatalf("handler observed bound generation %d, want 1", g)
	}
}

// TestDrainSendsHostShuttingDownToAlreadyReadIdleConnRequest verifies the race
// where serveConn has already scanned a full request on a connection with
// active==0 when Drain runs: because Drain uses SetReadDeadline instead of
// closing the write half prematurely, serveConn flushes ErrHostShuttingDown
// rather than dropping the frame to EOF.
func TestDrainSendsHostShuttingDownToAlreadyReadIdleConnRequest(t *testing.T) {
	pipe := fmt.Sprintf(`\\.\pipe\reims-go-control-scan-race-%d`, time.Now().UnixNano())
	scanned := make(chan struct{})
	releaseScan := make(chan struct{})
	swept := make(chan struct{})
	var calls atomic.Int32

	server, err := listenWithHooks(pipe, func(ctx context.Context, pluginID, channel string, message json.RawMessage) (json.RawMessage, error) {
		calls.Add(1)
		return json.RawMessage(`{"unexpected":true}`), nil
	}, Options{}, serverHooks{
		afterScan: func() {
			close(scanned)
			<-releaseScan
		},
		afterDrainSweep: func() {
			close(swept)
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

	if err := json.NewEncoder(conn).Encode(Request{
		PluginID:  HostPluginID,
		Channel:   ChannelAutoInstall,
		Message:   json.RawMessage(`{"op":"raced"}`),
		RequestID: json.RawMessage("1"),
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-scanned:
	case <-time.After(3 * time.Second):
		t.Fatal("serveConn did not scan request")
	}

	drainDone := make(chan error, 1)
	go func() {
		drainCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		drainDone <- server.Drain(drainCtx)
	}()

	// Wait deterministically for Drain to finish setting closing=true and
	// applying SetReadDeadline to every registered connection while active==0.
	select {
	case <-swept:
	case <-time.After(3 * time.Second):
		t.Fatal("Drain did not complete connection sweep")
	}
	close(releaseScan)

	sc := bufio.NewScanner(conn)
	if !sc.Scan() {
		t.Fatalf("expected ErrHostShuttingDown frame instead of EOF, err=%v", sc.Err())
	}
	var resp Response
	if err := json.Unmarshal(sc.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if string(resp.RequestID) != "1" || resp.Error != ErrHostShuttingDown.Error() {
		t.Fatalf("response = %+v, want id=1 error=%q", resp, ErrHostShuttingDown.Error())
	}
	select {
	case err := <-drainDone:
		if err != nil {
			t.Fatalf("Drain returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Drain did not complete")
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("handler calls = %d, want 0", got)
	}
}

// TestSetGenerationAtomicWithAcceptRegistration proves that Server.SetGeneration
// coordinates under the same s.mu lock as acceptLoop's s.conns[conn] = cs
// registration: bumping the generation immediately after registration (before
// OnSessionStart or serveConn runs) keeps the old connection pinned to gen 1,
// rejects its requests with ErrHostNotReady without calling the handler, and
// suppresses OnSessionEnd when the stale connection closes.
func TestSetGenerationAtomicWithAcceptRegistration(t *testing.T) {
	pipe := fmt.Sprintf(`\\.\pipe\reims-go-control-setgen-%d`, time.Now().UnixNano())
	registered := make(chan string, 1)
	releaseRegister := make(chan struct{})
	var handlerCalls atomic.Int32
	var sessionEndCalls atomic.Int32

	server, err := listenWithHooks(pipe, func(ctx context.Context, pluginID, channel string, message json.RawMessage) (json.RawMessage, error) {
		handlerCalls.Add(1)
		return json.RawMessage(`{"ok":true}`), nil
	}, Options{
		InitialGeneration: 1,
		OnSessionEnd: func(session string, targets []Target) {
			sessionEndCalls.Add(1)
		},
	}, serverHooks{
		afterRegister: func(session string) {
			registered <- session
			<-releaseRegister
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()

	dialCtx, dialCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer dialCancel()
	conn, err := winio.DialPipeContext(dialCtx, pipe)
	if err != nil {
		t.Fatal(err)
	}

	var sid string
	select {
	case sid = <-registered:
	case <-time.After(3 * time.Second):
		t.Fatal("acceptLoop did not register connection")
	}

	// Simulate a reload calling SetGeneration(2) right after s.conns[conn] = cs
	// and before OnSessionStart or serveConn can run.
	server.SetGeneration(2)
	if boundGen, ok := server.SessionGeneration(sid); !ok || boundGen != 1 {
		t.Fatalf("SessionGeneration(%q) = (%d, %v), want (1, true)", sid, boundGen, ok)
	}
	close(releaseRegister)

	enc := json.NewEncoder(conn)
	if err := enc.Encode(Request{
		PluginID:  HostPluginID,
		Channel:   ChannelAutoInstall,
		Message:   json.RawMessage(`{}`),
		RequestID: json.RawMessage("1"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := enc.Encode(Request{CloseInput: true}); err != nil {
		t.Fatal(err)
	}

	sc := bufio.NewScanner(conn)
	if !sc.Scan() {
		t.Fatalf("expected ErrHostNotReady frame, got err=%v", sc.Err())
	}
	var resp Response
	if err := json.Unmarshal(sc.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Error != ErrHostNotReady.Error() {
		t.Fatalf("response error = %q, want %q", resp.Error, ErrHostNotReady.Error())
	}
	_ = conn.Close()
	_ = server.Close()

	if got := handlerCalls.Load(); got != 0 {
		t.Fatalf("handlerCalls = %d, want 0", got)
	}
	if got := sessionEndCalls.Load(); got != 0 {
		t.Fatalf("sessionEndCalls = %d, want 0", got)
	}
	if _, ok := server.SessionGeneration(sid); ok {
		t.Fatal("SessionGeneration must be cleaned up after connection exit")
	}
}
