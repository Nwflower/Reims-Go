package desktopcore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/app"
	"github.com/Nwflower/reims-go/internal/appwindow"
	"github.com/Nwflower/reims-go/internal/corectl"
	"github.com/Nwflower/reims-go/internal/executil"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/nativemode/prociso"
	"github.com/Nwflower/reims-go/internal/uihost"
	"github.com/Nwflower/reims-go/internal/uishell"
)

// Use the real child command line, bootstrap, authenticated shell and renderer
// probe. Replace only native window operations so tests need no display.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case UIArg:
			if len(os.Args) != 2 {
				os.Exit(2)
			}
			if err := testView(); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			os.Exit(0)
		case "test-renderer":
			time.Sleep(time.Minute)
			os.Exit(1)
		case "test-forward":
			w, ok := appwindow.ParseWindowArgs(os.Args[2:])
			lock, err := acquire(context.Background(), testID, w)
			if !ok || err != nil || lock != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			os.Exit(0)
		case "test-update":
			c, err := corectl.Discover(context.Background(), testID)
			if err == nil {
				_, err = c.PrepareUpdate(context.Background())
			}
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			os.Exit(0)
		}
	}
	os.Exit(m.Run())
}

type testWindow struct {
	uihost.UIHost
	quit   chan struct{}
	events chan string
	pong   func(...any)
}

func (w *testWindow) EventsOn(_ context.Context, name string, fn func(...any)) func() {
	if name == "reims:ui-pong" {
		w.pong = fn
	}
	return func() {}
}
func (w *testWindow) emit(_ context.Context, name string, args ...any) {
	switch name {
	case "reims:ui-ping":
		w.pong()
	case "reims:tray-select-vm":
		w.events <- args[0].(string)
	}
}
func (w *testWindow) WindowShow(context.Context) {
	if os.Getenv("TEST_EXIT_ON_SHOW") != "" {
		os.Exit(1)
	}
}
func (w *testWindow) WindowUnminimise(context.Context)       {}
func (w *testWindow) WindowHide(context.Context)             {}
func (w *testWindow) WindowIsMinimised(context.Context) bool { return false }
func (w *testWindow) Quit(context.Context) {
	if os.Getenv("TEST_STUCK_UI") == "" {
		close(w.quit)
	}
}
func (w *testWindow) ClipboardGetText(ctx context.Context) (string, error) {
	select {
	case e := <-w.events:
		return e, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func testView() error {
	c, err := readBootstrap(os.Stdin)
	if err != nil {
		return err
	}
	if want := os.Getenv("TEST_EXPECT_WEBVIEW_PATH"); want != "" && c.WebviewUserDataPath != want {
		return fmt.Errorf("WebviewUserDataPath = %q, want %q", c.WebviewUserDataPath, want)
	}
	if _, err = os.Stdin.Stat(); err == nil {
		return errors.New("bootstrap left open")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	w := &testWindow{quit: make(chan struct{}), events: make(chan string, 8)}
	s := uishell.Shell{Host: w, Emit: w.emit}
	proxy, err := s.Connect(ctx, c)
	if err != nil {
		return err
	}
	defer s.Close()
	s.Startup(ctx)
	if err = s.Ready(ctx); err != nil {
		return err
	}
	switch os.Getenv("TEST_VIEW_CLOSE") {
	case "titlebar":
		go proxy.RequestClose()
	case "window":
		s.BeforeClose(ctx)
	}
	if os.Getenv("TEST_RENDERER") != "" {
		child := executil.CommandHidden(ctx, os.Args[0], "test-renderer")
		if err = child.Start(); err != nil {
			return err
		}
		w.events <- strconv.Itoa(child.Process.Pid)
		defer child.Wait()
	} else {
		w.events <- "ready"
	}
	select {
	case <-w.quit:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func fixture(t *testing.T) (*manager, <-chan *uihost.Session) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("LOCALAPPDATA", root)
	t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(root, "location.json"))
	t.Setenv("REIMS_GO_DATA_ROOT", root)
	a, h := app.New(nil, appwindow.WindowArgs{Background: true, DataRoot: root})
	attached := make(chan *uihost.Session, 16)
	attach := h.AttachUI
	h.AttachUI = func(host uihost.UIHost) *uihost.Session {
		session := attach(host)
		attached <- session
		return session
	}
	m := newManager(t.Context(), a, h, nil)
	// Exercise the same WindowHide signal as App.beforeClose without installing
	// a real system tray icon on the test machine.
	m.hooks.OnBeforeClose = func(ctx context.Context) bool { m.bridge.WindowHide(ctx); return true }
	t.Cleanup(m.Close)
	return m, attached
}

func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(8 * time.Second):
		t.Fatal("timeout")
	}
	panic("unreachable")
}

func readEvent(t *testing.T, m *manager) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	e, err := m.bridge.ClipboardGetText(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestFocusImmediatelyAfterEnsureUI(t *testing.T) {
	m, installed := fixture(t)
	attach := m.hooks.AttachUI
	release := make(chan struct{})
	m.hooks.AttachUI = func(host uihost.UIHost) *uihost.Session {
		session := attach(host)
		select {
		case <-release:
		case <-m.ctx.Done():
		}
		return session
	}
	for i := range 5 {
		result := make(chan error, 1)
		go func() {
			err := m.EnsureUI()
			if err == nil {
				err = m.bridge.FocusWindow(t.Context())
			}
			result <- err
		}()
		receive(t, installed)
		if m.attached() {
			t.Fatal("session visible before AttachUI returned")
		}
		select {
		case err := <-result:
			t.Fatalf("EnsureUI returned during attachment: %v", err)
		case release <- struct{}{}:
		}
		if err := receive(t, result); err != nil {
			t.Fatalf("first focus on generation %d: %v", i, err)
		}
		m.app.RequestClose()
		receive(t, m.current.done)
	}
}

func TestBackgroundTrayAndCrash(t *testing.T) {
	m, attached := fixture(t)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if err := m.EnsureUI(); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	first := receive(t, attached)
	if !first.IsAlive() || len(attached) != 0 || !m.attached() {
		t.Fatal("expected one authenticated view")
	}
	old := m.current
	if old.conn.Peer().PID != old.child.PID() {
		t.Fatal("wrong child")
	}
	if readEvent(t, m) != "ready" {
		t.Fatal("missing renderer")
	}
	m.app.RequestClose()
	receive(t, old.done)
	if m.ctx.Err() != nil || first.IsAlive() || m.attached() {
		t.Fatal("tray close left view alive or quit Core")
	}
	if code, err := old.child.Wait(); err != nil || code != 0 {
		t.Fatalf("not a graceful exit: %d %v", code, err)
	}
	m.bridge.EventsEmit(t.Context(), "reims:tray-select-vm", "queued")
	m.hooks.OnSecondInstanceLaunch(uihost.SecondInstanceEvent{})
	second := receive(t, attached)
	firstEvent, secondEvent := readEvent(t, m), readEvent(t, m)
	if second.Generation() == first.Generation() || m.current == old || firstEvent != "queued" && secondEvent != "queued" {
		t.Fatal("reopen lost generation or tray command")
	}
	if !errors.Is(m.app.ResolveConfirmRequest(first.PromptID("confirm", 1), true, 1, false), uihost.ErrDetached) {
		t.Fatal("old approval accepted")
	}
	crashed := m.current
	if err := crashed.child.Kill(); err != nil {
		t.Fatal(err)
	}
	receive(t, crashed.conn.Closed())
	if second.IsAlive() || !errors.Is(m.app.ResolveElevationRequest(second.PromptID("elevate", 1), true), uihost.ErrDetached) {
		t.Fatal("old elevation still authorized")
	}
	if err := m.EnsureUI(); err != nil {
		t.Fatal(err)
	}
	third := receive(t, attached)
	if !third.IsAlive() || m.ctx.Err() != nil {
		t.Fatal("Core failed to recover")
	}
	m.app.QuitApp()
	receive(t, m.ctx.Done())
	receive(t, m.current.done)
}

func TestBackgroundStartupDoesNotLaunchView(t *testing.T) {
	m, attached := fixture(t)
	m.hooks.OnStartup = func(context.Context) {}
	if err := m.run(true, nil, m.quit, nil); err != nil || len(attached) != 0 {
		t.Fatalf("background launched UI: %v", err)
	}
}

func TestPrelaunchDuringStartupAndConcurrentFocus(t *testing.T) {
	m, attached := fixture(t)
	installed, focusing := make(chan struct{}), make(chan struct{})
	attach := m.hooks.AttachUI
	m.hooks.AttachUI = func(host uihost.UIHost) *uihost.Session {
		session := attach(host)
		close(installed)
		select {
		case <-focusing:
		case <-m.ctx.Done():
		}
		return session
	}
	m.hooks.Core.EnsureUI = func() error {
		close(focusing)
		return m.EnsureUI()
	}
	// Hold startup as a slow plugin would, until a second launch has
	// focused the very same view that is still attaching.
	m.hooks.OnStartup = func(ctx context.Context) {
		receive(t, installed)
		if err := m.hooks.OnSecondInstanceLaunch(uihost.SecondInstanceEvent{}); err != nil {
			t.Fatal(err)
		}
		if !m.attached() || len(attached) != 1 || readEvent(t, m) != "ready" {
			t.Fatal("expected one ready renderer before startup completed")
		}
	}
	if err := m.run(false, nil, m.quit, nil); err != nil {
		t.Fatal(err)
	}
}

func TestPrelaunchReapedBeforeShutdown(t *testing.T) {
	for _, cancelEarly := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancel=%t", cancelEarly), func(t *testing.T) {
			m, attached := fixture(t)
			var view *generation
			m.hooks.OnStartup = func(context.Context) {
				receive(t, attached)
				m.mu.Lock()
				view = m.current
				m.mu.Unlock()
				if view == nil {
					t.Fatal("prelaunch failed")
				}
				if cancelEarly {
					m.quit()
				}
			}
			shutdown := false
			m.hooks.OnShutdown = func(ctx context.Context) {
				shutdown = true
				if ctx.Err() == nil || m.current != nil || m.attached() {
					t.Error("shutdown before cancellation and UI cleanup")
				}
				select {
				case <-view.done:
				default:
					t.Error("shutdown before job and child were reaped")
				}
			}
			failure := errors.New("start lock failed")
			err := m.run(false, func(corectl.Options) error { return failure }, func() {
				t.Fatal("published a failed startup")
			}, nil)
			if !shutdown || cancelEarly && err != nil || !cancelEarly && !errors.Is(err, failure) {
				t.Fatalf("shutdown=%t, err=%v", shutdown, err)
			}
		})
	}
}

func TestLockFailureDuringUIBootstrap(t *testing.T) {
	m, attached := fixture(t)
	attach := m.hooks.AttachUI
	returned := make(chan struct{})
	m.hooks.AttachUI = func(host uihost.UIHost) *uihost.Session {
		defer close(returned)
		session := attach(host)
		<-m.ctx.Done()
		return session
	}
	m.hooks.OnStartup = func(context.Context) { receive(t, attached) }
	m.hooks.OnShutdown = func(context.Context) {
		select {
		case <-returned:
		default:
			t.Error("shutdown raced a blocked AttachUI")
		}
		if m.attached() || m.current != nil {
			t.Error("bootstrap outlived failed startup")
		}
	}
	failure := errors.New("lock failed during attach")
	if err := m.run(false, func(corectl.Options) error { return failure }, func() {
		t.Fatal("released startup after lock failure")
	}, nil); !errors.Is(err, failure) {
		t.Fatal(err)
	}
}

func TestRetiredCloseCannotQuitReplacement(t *testing.T) {
	for _, mode := range []string{"titlebar", "window"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("TEST_VIEW_CLOSE", mode)
			m, attached := fixture(t)
			entered, resume := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(resume) })
			defer unblock()
			m.hooks.OnBeforeClose = func(ctx context.Context) bool {
				close(entered)
				<-resume
				m.bridge.WindowHide(ctx)
				return false
			}
			if err := m.EnsureUI(); err != nil {
				t.Fatal(err)
			}
			old := m.current
			first := receive(t, attached)
			receive(t, entered)
			if err := old.child.Kill(); err != nil {
				t.Fatal(err)
			}
			receive(t, old.done)
			t.Setenv("TEST_VIEW_CLOSE", "")
			if err := m.EnsureUI(); err != nil {
				t.Fatal(err)
			}
			second := receive(t, attached)
			unblock()
			old.conn.Wait()
			if m.ctx.Err() != nil || first.IsAlive() || !second.IsAlive() || readEvent(t, m) != "ready" {
				t.Fatal("stale close reached replacement")
			}
		})
	}
}

func TestJobContainsRenderer(t *testing.T) {
	t.Setenv("TEST_RENDERER", "1")
	m, _ := fixture(t)
	if err := m.EnsureUI(); err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(readEvent(t, m))
	if err != nil {
		t.Fatal(err)
	}
	ct, ok := host.ProcessCreateTime(uint32(pid))
	if !ok {
		t.Fatal("renderer did not start")
	}
	m.current.job.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := prociso.WaitProcessExit(ctx, uint32(pid), uint64(ct)); err != nil {
		t.Fatal("renderer orphaned", err)
	}
	receive(t, m.current.exited)
	receive(t, m.current.done)
	if m.ctx.Err() != nil {
		t.Fatal("job killed Core")
	}
}

func TestStuckViewBoundedClose(t *testing.T) {
	t.Setenv("TEST_STUCK_UI", "1")
	m, _ := fixture(t)
	if err := m.EnsureUI(); err != nil {
		t.Fatal(err)
	}
	if readEvent(t, m) != "ready" {
		t.Fatal("missing renderer")
	}
	start := time.Now()
	m.app.RequestClose()
	receive(t, m.current.done)
	if elapsed := time.Since(start); elapsed < closeTimeout || elapsed > closeTimeout+3*time.Second {
		t.Fatal("bad shutdown deadline", elapsed)
	}
	m.app.QuitApp()
	receive(t, m.ctx.Done())
}

func TestWebviewPreparePropagateAndPreserveLegacyThroughReady(t *testing.T) {
	t.Run("prepares once and propagates path across reopens through ready", func(t *testing.T) {
		wantPath := filepath.Join(t.TempDir(), "webview2")
		t.Setenv("TEST_EXPECT_WEBVIEW_PATH", wantPath)

		m, attached := fixture(t)
		var prepareCalls atomic.Int32
		m.prepareWebview = func() string {
			prepareCalls.Add(1)
			return wantPath
		}

		if err := m.EnsureUI(); err != nil {
			t.Fatal(err)
		}
		receive(t, attached)
		if readEvent(t, m) != "ready" {
			t.Fatal("missing first renderer")
		}
		if prepareCalls.Load() != 1 {
			t.Fatalf("prepareWebview calls = %d, want 1", prepareCalls.Load())
		}

		// Closing to tray and reopening must reuse the prepared path without re-preparing.
		old := m.current
		m.app.RequestClose()
		receive(t, old.done)

		if err := m.EnsureUI(); err != nil {
			t.Fatal(err)
		}
		receive(t, attached)
		if readEvent(t, m) != "ready" {
			t.Fatal("missing second renderer")
		}
		if prepareCalls.Load() != 1 {
			t.Fatalf("prepareWebview calls after reopen = %d, want 1", prepareCalls.Load())
		}
	})

	t.Run("rollback writes new preferences then re-upgrade reaches ready without deleting legacy copy", func(t *testing.T) {
		root := t.TempDir()
		target := filepath.Join(root, "local", "reims-go", "webview2")
		targetPref := filepath.Join(target, "EBWebView", "Default", "Preferences")
		if err := os.MkdirAll(filepath.Dir(targetPref), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(targetPref, []byte(`{"theme":"v1"}`), 0o644); err != nil {
			t.Fatal(err)
		}

		// Simulate rolling back to an older executable and writing newer preferences there.
		legacyPref := filepath.Join(root, "roaming", "reims-go-v0.3.1-windows-amd64.exe", "EBWebView", "Default", "Preferences")
		if err := os.MkdirAll(filepath.Dir(legacyPref), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(legacyPref, []byte(`{"theme":"rollback-new-pref"}`), 0o644); err != nil {
			t.Fatal(err)
		}

		t.Setenv("TEST_EXPECT_WEBVIEW_PATH", target)
		m, attached := fixture(t)
		m.prepareWebview = func() string { return target }

		if err := m.EnsureUI(); err != nil {
			t.Fatal(err)
		}
		receive(t, attached)
		if readEvent(t, m) != "ready" {
			t.Fatal("missing upgraded renderer")
		}

		gotLegacy, err := os.ReadFile(legacyPref)
		if err != nil {
			t.Fatalf("legacy profile written during rollback must remain intact after Ready: %v", err)
		}
		if string(gotLegacy) != `{"theme":"rollback-new-pref"}` {
			t.Fatalf("legacy rollback preferences = %q, want %q", string(gotLegacy), `{"theme":"rollback-new-pref"}`)
		}
		gotTarget, err := os.ReadFile(targetPref)
		if err != nil || string(gotTarget) != `{"theme":"v1"}` {
			t.Fatalf("target preferences = %q (err=%v), want %q", string(gotTarget), err, `{"theme":"v1"}`)
		}
	})
}
