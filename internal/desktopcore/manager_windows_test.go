package desktopcore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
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
	m := newManager(t.Context(), a, h)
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
	if err := m.start(true); err != nil || m.current != nil || m.attached() {
		t.Fatal("background created UI", err)
	}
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
	if err := m.start(false); err != nil {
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
