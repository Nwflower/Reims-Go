package console

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/qmp"
	"github.com/Nwflower/reims-go/internal/testutil/socketdir"
)

func waitForCondition(t *testing.T, condition func() bool, message string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal(message)
}

func TestManagerReusesSessionAcrossSequentialOperations(t *testing.T) {
	m := NewManager()
	defer m.Close()
	sessions := []*fakeQMPSession{}
	m.dial = func(context.Context, string) (qmpSession, error) {
		s := &fakeQMPSession{}
		sessions = append(sessions, s)
		return s, nil
	}

	ctx := t.Context()
	dir := t.TempDir()
	if _, err := m.Screendump(ctx, dir, "frame.ppm"); err != nil {
		t.Fatalf("Screendump: %v", err)
	}
	if available, err := m.PointerAvailable(ctx, dir); err != nil || available {
		t.Fatalf("PointerAvailable = %v, %v; want false without absolute mouse", available, err)
	}
	if err := m.MouseMove(ctx, dir, 10, 10, 100, 100); err != nil {
		t.Fatalf("MouseMove: %v", err)
	}
	if err := m.SendKey(ctx, dir, "a", true); err != nil {
		t.Fatalf("SendKey down: %v", err)
	}
	if err := m.SendKey(ctx, dir, "a", false); err != nil {
		t.Fatalf("SendKey up: %v", err)
	}
	if len(sessions) != 1 || sessions[0].closed.Load() {
		t.Fatalf("sessions=%d closed=%v, want one reused session", len(sessions), len(sessions) > 0 && sessions[0].closed.Load())
	}
	if got := len(sessions[0].commands); got != 5 {
		t.Fatalf("commands = %v, want 5 on the reused session", sessions[0].commands)
	}
	m.Close()
	if !sessions[0].closed.Load() {
		t.Fatal("Close did not release the reused session")
	}
}

func TestManagerIdleSessionExpires(t *testing.T) {
	m := NewManager()
	defer m.Close()
	m.idleTimeout = 40 * time.Millisecond
	sessions := []*fakeQMPSession{}
	m.dial = func(context.Context, string) (qmpSession, error) {
		s := &fakeQMPSession{}
		sessions = append(sessions, s)
		return s, nil
	}

	ctx := t.Context()
	dir := t.TempDir()
	if _, err := m.Screendump(ctx, dir, "frame.ppm"); err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 || sessions[0].closed.Load() {
		t.Fatalf("sessions=%d, want one open cached session", len(sessions))
	}
	waitForCondition(t, func() bool { return sessions[0].closed.Load() }, "idle session was not closed after the idle timeout")
	if _, err := m.Screendump(ctx, dir, "frame.ppm"); err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 2 || sessions[1].closed.Load() {
		t.Fatalf("sessions=%d, want a fresh open session after expiry", len(sessions))
	}
}

func TestReleaseAfterUseYieldsBothNewAndReusedSessions(t *testing.T) {
	m := NewManager()
	defer m.Close()
	var missing context.Context
	if _, err := m.Screendump(ReleaseAfterUse(missing), t.TempDir(), "frame.ppm"); err == nil {
		t.Fatal("expected a missing context to be rejected")
	}
	var sessions []*fakeQMPSession
	m.dial = func(context.Context, string) (qmpSession, error) {
		s := &fakeQMPSession{}
		sessions = append(sessions, s)
		return s, nil
	}
	ctx, dir := t.Context(), t.TempDir()
	for _, tc := range []struct {
		ctx    context.Context
		count  int
		closed bool
	}{
		{ReleaseAfterUse(ctx), 1, true},
		{ctx, 2, false},
		{ReleaseAfterUse(ctx), 2, true},
		{ctx, 3, false},
		{ctx, 3, false},
	} {
		if _, err := m.Screendump(tc.ctx, dir, "frame.ppm"); err != nil {
			t.Fatal(err)
		}
		if len(sessions) != tc.count || sessions[tc.count-1].closed.Load() != tc.closed {
			t.Fatalf("got %d sessions, want %d with last closed=%v", len(sessions), tc.count, tc.closed)
		}
	}
}

func TestWithVMClosesCachedSessionAndDoesNotCacheNested(t *testing.T) {
	m := NewManager()
	defer m.Close()
	sessions := []*fakeQMPSession{}
	m.dial = func(context.Context, string) (qmpSession, error) {
		s := &fakeQMPSession{}
		sessions = append(sessions, s)
		return s, nil
	}

	ctx := t.Context()
	dir := t.TempDir()
	if _, err := m.Screendump(ctx, dir, "frame.ppm"); err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 || sessions[0].closed.Load() {
		t.Fatalf("expected one cached session before WithVM")
	}
	if err := m.WithVM(ctx, dir, func(opCtx context.Context) error {
		if !sessions[0].closed.Load() {
			t.Error("WithVM did not close the cached session before running its callback")
		}
		if _, err := m.Screendump(opCtx, dir, "frame.ppm"); err != nil {
			return err
		}
		if len(sessions) != 2 || !sessions[1].closed.Load() {
			t.Errorf("nested operation left its session open: sessions=%d closed=%v",
				len(sessions), len(sessions) > 1 && sessions[1].closed.Load())
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Screendump(ctx, dir, "frame.ppm"); err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 3 || sessions[2].closed.Load() {
		t.Fatalf("sessions=%d closed=%v, want a fresh cached session after WithVM",
			len(sessions), len(sessions) > 2 && sessions[2].closed.Load())
	}
}

func TestForgetReleasesOnlyTargetVMSession(t *testing.T) {
	m := NewManager()
	defer m.Close()
	dials := map[string]int{}
	sessions := map[string][]*fakeQMPSession{}
	m.dial = func(_ context.Context, vmDir string) (qmpSession, error) {
		s := &fakeQMPSession{}
		dials[vmDir]++
		sessions[vmDir] = append(sessions[vmDir], s)
		return s, nil
	}

	ctx := t.Context()
	dirA, dirB := t.TempDir(), t.TempDir()
	for _, dir := range []string{dirA, dirB} {
		if _, err := m.Screendump(ctx, dir, "frame.ppm"); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.Forget(ctx, dirA); err != nil {
		t.Fatal(err)
	}
	if !sessions[dirA][0].closed.Load() {
		t.Fatal("Forget did not close the target VM's cached session")
	}
	if sessions[dirB][0].closed.Load() {
		t.Fatal("Forget closed another VM's cached session")
	}
	if _, err := m.Screendump(ctx, dirA, "frame.ppm"); err != nil {
		t.Fatal(err)
	}
	if dials[dirA] != 2 || dials[dirB] != 1 {
		t.Fatalf("dials = %v, want only the forgotten VM to redial", dials)
	}

	done := make(chan error, 1)
	go func() {
		done <- m.WithVM(ctx, dirB, func(opCtx context.Context) error {
			return m.Forget(opCtx, dirB)
		})
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Forget inside WithVM: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Forget inside WithVM deadlocked")
	}
	if !sessions[dirB][0].closed.Load() {
		t.Fatal("Forget inside WithVM did not close the cached session")
	}
}

func TestCloseReleasesAllCachedSessionsAndStopsCaching(t *testing.T) {
	m := NewManager()
	sessions := []*fakeQMPSession{}
	m.dial = func(context.Context, string) (qmpSession, error) {
		s := &fakeQMPSession{}
		sessions = append(sessions, s)
		return s, nil
	}

	ctx := t.Context()
	dirA, dirB := t.TempDir(), t.TempDir()
	if _, err := m.Screendump(ctx, dirA, "frame.ppm"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Screendump(ctx, dirB, "frame.ppm"); err != nil {
		t.Fatal(err)
	}
	m.Close()
	if !sessions[0].closed.Load() || !sessions[1].closed.Load() {
		t.Fatal("Close did not release every cached session")
	}
	if _, err := m.Screendump(ctx, dirA, "frame.ppm"); err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 3 || !sessions[2].closed.Load() {
		t.Fatalf("sessions=%d closed=%v, want session closed instead of cached after Close",
			len(sessions), len(sessions) > 2 && sessions[2].closed.Load())
	}
	if _, err := m.Screendump(ctx, dirA, "frame.ppm"); err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 4 || !sessions[3].closed.Load() {
		t.Fatalf("sessions=%d, want a fresh dial for every operation after Close", len(sessions))
	}
}

type scriptedQMPSession struct {
	mu       sync.Mutex
	commands []string
	closed   atomic.Bool
	execute  func(cmd string) error
}

func (s *scriptedQMPSession) Execute(cmd string, _ any) error {
	s.mu.Lock()
	s.commands = append(s.commands, cmd)
	s.mu.Unlock()
	if s.execute != nil {
		return s.execute(cmd)
	}
	return nil
}

func (s *scriptedQMPSession) Query(cmd string, _ any) (json.RawMessage, error) {
	if err := s.Execute(cmd, nil); err != nil {
		return nil, err
	}
	return json.RawMessage(`[]`), nil
}

func (s *scriptedQMPSession) Screendump(string) (string, error) {
	if err := s.Execute("screendump", nil); err != nil {
		return "", err
	}
	return "ppm", nil
}

func (s *scriptedQMPSession) Close() error {
	s.closed.Store(true)
	return nil
}

type timeoutError struct{}

func (*timeoutError) Error() string   { return "i/o timeout" }
func (*timeoutError) Timeout() bool   { return true }
func (*timeoutError) Temporary() bool { return true }

func primedScriptedManager(t *testing.T) (*Manager, string, *[]*scriptedQMPSession) {
	t.Helper()
	m := NewManager()
	t.Cleanup(m.Close)
	sessions := []*scriptedQMPSession{}
	m.dial = func(context.Context, string) (qmpSession, error) {
		s := &scriptedQMPSession{}
		sessions = append(sessions, s)
		return s, nil
	}
	dir := t.TempDir()
	if _, err := m.Screendump(t.Context(), dir, "frame.ppm"); err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 {
		t.Fatalf("dialed %d sessions, want 1", len(sessions))
	}
	return m, dir, &sessions
}

func TestManagerReplacesStaleCachedSessionOnce(t *testing.T) {
	m, dir, sessions := primedScriptedManager(t)
	stale := (*sessions)[0]
	stale.execute = func(string) error { return io.EOF }

	if _, err := m.Screendump(t.Context(), dir, "frame.ppm"); err != nil {
		t.Fatalf("Screendump after stale session: %v", err)
	}
	if len(*sessions) != 2 {
		t.Fatalf("sessions=%d, want one transparent redial", len(*sessions))
	}
	if !stale.closed.Load() {
		t.Fatal("stale cached session was not closed")
	}
	replacement := (*sessions)[1]
	if replacement.closed.Load() || len(replacement.commands) != 1 {
		t.Fatalf("replacement closed=%v commands=%v", replacement.closed.Load(), replacement.commands)
	}
}

func TestManagerDoesNotRetryAfterCommandSucceeded(t *testing.T) {
	m, dir, sessions := primedScriptedManager(t)
	cached := (*sessions)[0]
	cached.execute = func(cmd string) error {
		if cmd == "second" {
			return io.EOF
		}
		return nil
	}

	err := m.withCancelableConn(t.Context(), dir, func(conn qmpSession) error {
		if err := conn.Execute("first", nil); err != nil {
			return err
		}
		return conn.Execute("second", nil)
	})
	if !errors.Is(err, io.EOF) {
		t.Fatalf("err = %v, want io.EOF", err)
	}
	if len(*sessions) != 1 {
		t.Fatalf("sessions=%d, want no redial after a command succeeded", len(*sessions))
	}
	if !cached.closed.Load() {
		t.Fatal("failed cached session was not closed")
	}
}

func TestManagerDoesNotRetryNonReconnectableFailures(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail error
	}{
		{name: "qmp protocol error", fail: errors.New("QMP screendump: GenericError: refused")},
		{name: "net timeout", fail: &timeoutError{}},
		{name: "deadline exceeded", fail: context.DeadlineExceeded},
		{name: "context canceled", fail: context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, dir, sessions := primedScriptedManager(t)
			cached := (*sessions)[0]
			cached.execute = func(string) error { return tc.fail }
			if _, err := m.Screendump(t.Context(), dir, "frame.ppm"); !errors.Is(err, tc.fail) {
				t.Fatalf("err = %v, want %v", err, tc.fail)
			}
			if len(*sessions) != 1 {
				t.Fatalf("sessions=%d, want no redial", len(*sessions))
			}
			if !cached.closed.Load() {
				t.Fatal("failed cached session was not closed")
			}
		})
	}
}

func TestManagerCanceledCachedSessionIsNotReused(t *testing.T) {
	m := NewManager()
	defer m.Close()
	sessions := []*scriptedQMPSession{}
	m.dial = func(context.Context, string) (qmpSession, error) {
		s := &scriptedQMPSession{}
		sessions = append(sessions, s)
		return s, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	dir := t.TempDir()
	if _, err := m.Screendump(ctx, dir, "frame.ppm"); err != nil {
		t.Fatal(err)
	}
	sessions[0].execute = func(string) error {
		cancel()
		return ctx.Err()
	}
	if _, err := m.Screendump(ctx, dir, "frame.ppm"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if len(sessions) != 1 || !sessions[0].closed.Load() {
		t.Fatalf("sessions=%d closed=%v, want canceled session closed without redial",
			len(sessions), sessions[0].closed.Load())
	}
	if _, err := m.Screendump(t.Context(), dir, "frame.ppm"); err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 2 || sessions[1].closed.Load() {
		t.Fatalf("sessions=%d, want a fresh cached session", len(sessions))
	}
}

type fakeUnixQMP struct {
	dropInputReply atomic.Bool
	ln             net.Listener
	accepts        atomic.Int32
	mu             sync.Mutex
	current        net.Conn
	commands       []string
}

func startFakeUnixQMP(t *testing.T, sock string) *fakeUnixQMP {
	t.Helper()
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen qmp: %v", err)
	}
	server := &fakeUnixQMP{ln: ln}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			server.accepts.Add(1)
			server.mu.Lock()
			server.current = nc
			server.mu.Unlock()
			go server.serve(nc)
		}
	}()
	return server
}

func (s *fakeUnixQMP) serve(nc net.Conn) {
	defer nc.Close()
	_, _ = io.WriteString(nc, `{"QMP":{"version":{"qemu":{"major":11,"minor":1,"micro":0}},"capabilities":[]}}`+"\n")
	sc := bufio.NewScanner(nc)
	for sc.Scan() {
		var req struct {
			Execute string `json:"execute"`
		}
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			return
		}
		s.mu.Lock()
		s.commands = append(s.commands, req.Execute)
		s.mu.Unlock()
		if req.Execute == "input-send-event" && s.dropInputReply.Swap(false) {
			return // QEMU received the event, but the client reads EOF.
		}
		reply := `{"return":{}}`
		if req.Execute == "query-mice" {
			reply = `{"return":[{"name":"qemu-xhci","index":0,"current":true,"absolute":true}]}`
		}
		if _, err := io.WriteString(nc, reply+"\n"); err != nil {
			return
		}
	}
}

func (s *fakeUnixQMP) closeCurrent() {
	s.mu.Lock()
	nc := s.current
	s.mu.Unlock()
	if nc != nil {
		_ = nc.Close()
	}
}

func TestManagerDialsReportedSocketOncePerSession(t *testing.T) {
	dir, other := socketdir.New(t), socketdir.New(t)
	path := qmp.SocketPath(other)
	server := startFakeUnixQMP(t, path)
	probes := 0
	m := NewManagerWithResolver(func(_ context.Context, got string) string {
		if got != dir {
			t.Fatalf("unexpected VM directory %q", got)
		}
		probes++
		return path
	})
	defer m.Close()
	for range 2 {
		if _, err := m.PointerAvailable(t.Context(), dir); err != nil {
			t.Fatal(err)
		}
	}
	if probes != 1 || server.accepts.Load() != 1 {
		t.Fatalf("probes = %d, connections = %d", probes, server.accepts.Load())
	}
}

func TestManagerDoesNotReplayInputAfterReplyEOF(t *testing.T) {
	for _, input := range []string{"key", "text", "click", "paste"} {
		t.Run(input, func(t *testing.T) {
			dir := socketdir.New(t)
			server := startFakeUnixQMP(t, qmp.SocketPath(dir))
			m := NewManager()
			defer m.Close()
			ctx := t.Context()
			if _, err := m.PointerAvailable(ctx, dir); err != nil {
				t.Fatal(err)
			}
			server.dropInputReply.Store(true)
			var err error
			switch input {
			case "key":
				err = m.SendKey(ctx, dir, "a", true)
			case "text":
				_, err = m.TypeText(ctx, dir, "abc", nil)
			case "click":
				err = m.MouseClick(ctx, dir, "left")
			case "paste":
				err = m.SendPasteShortcut(ctx, dir)
			}
			if !qmp.IsTransportError(err) || server.dropInputReply.Load() || server.accepts.Load() != 1 {
				t.Fatalf("input must be delivered once without redial: err=%v accepts=%d", err, server.accepts.Load())
			}
			if _, err := m.PointerAvailable(ctx, dir); err != nil || server.accepts.Load() != 2 {
				t.Fatalf("next operation must redial: err=%v accepts=%d", err, server.accepts.Load())
			}
		})
	}
}

func TestManagerRetriesInputOnLocallyClosedSocket(t *testing.T) {
	dir := socketdir.New(t)
	server := startFakeUnixQMP(t, qmp.SocketPath(dir))
	m := NewManager()
	defer m.Close()
	conn, err := qmp.Dial(t.Context(), "unix", qmp.SocketPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	key, err := lockKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	m.putSession(key, conn, time.Now())
	if err := m.SendKey(t.Context(), dir, "a", true); err != nil || server.accepts.Load() != 2 {
		t.Fatalf("expected one redial before delivery, err=%v accepts=%d", err, server.accepts.Load())
	}
}

func TestManagerReusesSingleUnixQMPConnectionEndToEnd(t *testing.T) {
	vmDir := socketdir.New(t)
	server := startFakeUnixQMP(t, qmp.SocketPath(vmDir))
	m := NewManager()
	defer m.Close()
	m.idleTimeout = 10 * time.Second

	ctx := t.Context()
	if _, err := m.Screendump(ctx, vmDir, "frame.ppm"); err != nil {
		t.Fatalf("Screendump: %v", err)
	}
	if available, err := m.PointerAvailable(ctx, vmDir); err != nil || !available {
		t.Fatalf("PointerAvailable = %v, %v; want true", available, err)
	}
	if err := m.MouseMove(ctx, vmDir, 10, 10, 100, 100); err != nil {
		t.Fatalf("MouseMove: %v", err)
	}
	if err := m.SendKey(ctx, vmDir, "a", true); err != nil {
		t.Fatalf("SendKey down: %v", err)
	}
	if err := m.SendKey(ctx, vmDir, "a", false); err != nil {
		t.Fatalf("SendKey up: %v", err)
	}
	if got := server.accepts.Load(); got != 1 {
		t.Fatalf("accepted %d QMP connections for sequential operations, want 1", got)
	}

	server.closeCurrent()
	if available, err := m.PointerAvailable(ctx, vmDir); err != nil || !available {
		t.Fatalf("PointerAvailable after server close = %v, %v; want transparent reconnect", available, err)
	}
	if got := server.accepts.Load(); got != 2 {
		t.Fatalf("accepted %d QMP connections after server close, want 2", got)
	}
}

func TestManagerConcurrentSessionLifecycle(t *testing.T) {
	m := NewManager()
	m.idleTimeout = time.Millisecond
	m.dial = func(context.Context, string) (qmpSession, error) {
		return &fakeQMPSession{}, nil
	}
	dirs := []string{t.TempDir(), t.TempDir()}
	ctx := t.Context()
	run := func(dir, kind string) error {
		switch kind {
		case "screendump":
			_, err := m.Screendump(ctx, dir, "frame.ppm")
			return err
		case "pointer":
			_, err := m.PointerAvailable(ctx, dir)
			return err
		case "move":
			return m.MouseMove(ctx, dir, 1, 1, 10, 10)
		case "forget":
			return m.Forget(ctx, dir)
		case "withvm":
			return m.WithVM(ctx, dir, func(opCtx context.Context) error {
				_, err := m.Screendump(opCtx, dir, "frame.ppm")
				return err
			})
		default:
			m.Close()
			return nil
		}
	}
	kinds := []string{"screendump", "pointer", "move", "forget", "withvm", "close"}
	var wg sync.WaitGroup
	for i, dir := range dirs {
		for j := range kinds {
			wg.Add(1)
			go func(dir, kind string) {
				defer wg.Done()
				for range 25 {
					if err := run(dir, kind); err != nil {
						t.Errorf("%s: %v", kind, err)
						return
					}
				}
			}(dir, kinds[(i+j)%len(kinds)])
		}
	}
	wg.Wait()
	m.Close()
}

func TestRunSessionClosesConnOnPanic(t *testing.T) {
	s := &fakeQMPSession{}
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected panic from operation")
		}
		if !s.closed.Load() {
			t.Fatal("runSession did not close connection on panic")
		}
	}()
	_, _, _ = runSession(t.Context(), s, true, true, func(qmpSession) error {
		panic("boom")
	})
}

func TestIsReconnectableErrRejectsRealQMPTimeout(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		nc, err := ln.Accept()
		if err != nil {
			return
		}
		defer nc.Close()
		_, _ = io.WriteString(nc, `{"QMP":{"version":{"qemu":{"major":11,"minor":1,"micro":0}}}}`+"\n")
		sc := bufio.NewScanner(nc)
		for sc.Scan() {
			var req struct {
				Execute string `json:"execute"`
			}
			if json.Unmarshal(sc.Bytes(), &req) != nil {
				return
			}
			if req.Execute == "qmp_capabilities" {
				_, _ = io.WriteString(nc, `{"return":{}}`+"\n")
			}
		}
	}()
	c, err := qmp.Dial(t.Context(), "tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer c.Close()
	_, err = c.QueryWithTimeout("query-status", nil, 50*time.Millisecond)
	if err == nil {
		t.Fatal("expected timeout error")
	}
	if !qmp.IsTransportError(err) {
		t.Fatalf("expected transport error, got %v", err)
	}
	if isReconnectableErr(err) {
		t.Fatalf("real QMP socket timeout must not be treated as reconnectable: %v", err)
	}
}

func TestManagerMaxLifetimeRotatesUnderContinuousPolling(t *testing.T) {
	m := NewManager()
	defer m.Close()
	m.idleTimeout = 2 * time.Second
	m.maxLifetime = 120 * time.Millisecond
	var mu sync.Mutex
	var sessions []*fakeQMPSession
	m.dial = func(context.Context, string) (qmpSession, error) {
		s := &fakeQMPSession{}
		mu.Lock()
		sessions = append(sessions, s)
		mu.Unlock()
		return s, nil
	}

	dir := t.TempDir()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := m.Screendump(t.Context(), dir, "frame.ppm"); err != nil {
			t.Fatalf("Screendump: %v", err)
		}
		mu.Lock()
		rotated := len(sessions) >= 2 && sessions[0].closed.Load()
		mu.Unlock()
		if rotated {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(sessions) < 2 || !sessions[0].closed.Load() {
		t.Fatalf("sessions=%d firstClosed=%v, want rotation after maxLifetime",
			len(sessions), len(sessions) > 0 && sessions[0].closed.Load())
	}
	if len(sessions[0].commands) < 2 {
		t.Fatalf("first session ran %d commands, want reuse before rotation", len(sessions[0].commands))
	}
}

func TestManagerMaxLifetimeClampsIdleTimer(t *testing.T) {
	m := NewManager()
	defer m.Close()
	m.idleTimeout = 10 * time.Second
	m.maxLifetime = 200 * time.Millisecond
	var sessions []*fakeQMPSession
	m.dial = func(context.Context, string) (qmpSession, error) {
		s := &fakeQMPSession{}
		sessions = append(sessions, s)
		return s, nil
	}

	dir := t.TempDir()
	if _, err := m.Screendump(t.Context(), dir, "frame.ppm"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(25 * time.Millisecond)
	if _, err := m.Screendump(t.Context(), dir, "frame.ppm"); err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 {
		t.Fatalf("sessions=%d, want second op to reuse the initial session", len(sessions))
	}
	waitForCondition(t, func() bool { return sessions[0].closed.Load() }, "idle timer was not clamped to remaining maxLifetime")
}

func TestManagerContinuousPollingAllowsExternalUnixQMPClient(t *testing.T) {
	vmDir := socketdir.New(t)
	ln, err := net.Listen("unix", qmp.SocketPath(vmDir))
	if err != nil {
		t.Fatalf("listen qmp: %v", err)
	}
	defer ln.Close()
	server := &fakeUnixQMP{ln: ln}
	// Serve strictly one client at a time to mirror QEMU's single-client QMP chardev.
	go func() {
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			server.accepts.Add(1)
			server.serve(nc)
		}
	}()

	m := NewManager()
	defer m.Close()
	m.idleTimeout = 2 * time.Second
	m.maxLifetime = 150 * time.Millisecond

	pollCtx, stopPoll := context.WithCancel(t.Context())
	var pollOps atomic.Int32
	pollErr := make(chan error, 1)
	pollDone := make(chan struct{})
	go func() {
		defer close(pollDone)
		for pollCtx.Err() == nil {
			if _, err := m.Screendump(pollCtx, vmDir, "frame.ppm"); err != nil {
				if pollCtx.Err() != nil {
					return
				}
				pollErr <- err
				return
			}
			pollOps.Add(1)
			select {
			case <-pollCtx.Done():
				return
			case <-time.After(10 * time.Millisecond):
			}
		}
	}()
	defer func() {
		stopPoll()
		<-pollDone
	}()

	waitForCondition(t, func() bool { return pollOps.Load() >= 3 }, "polling did not start")
	extCtx, extCancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer extCancel()
	extConn, err := qmp.Dial(extCtx, "unix", qmp.SocketPath(vmDir))
	if err != nil {
		t.Fatalf("external qmp.Dial blocked during continuous polling: %v", err)
	}
	if _, err := extConn.Query("query-status", nil); err != nil {
		_ = extConn.Close()
		t.Fatalf("external Query: %v", err)
	}
	_ = extConn.Close()
	stopPoll()
	<-pollDone

	select {
	case err := <-pollErr:
		t.Fatalf("continuous polling failed: %v", err)
	default:
	}
	if ops, accepts := pollOps.Load(), server.accepts.Load(); ops < 3 || accepts < 2 {
		t.Fatalf("ops=%d accepts=%d, want reused polling plus external client accept", ops, accepts)
	}
}
