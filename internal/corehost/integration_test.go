package corehost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/app"
	"github.com/Nwflower/reims-go/internal/corehost/protocol"
	"github.com/Nwflower/reims-go/internal/coreipc"
	"github.com/Nwflower/reims-go/internal/executil"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/uihost"
	"github.com/Nwflower/reims-go/internal/uishell"
	proxy "github.com/Nwflower/reims-go/internal/uishell/app"
)

func self(t *testing.T) coreipc.Peer {
	p := coreipc.Peer{PID: os.Getpid()}
	if runtime.GOOS == "windows" {
		var ok bool
		if p.CreateTime100ns, ok = host.ProcessCreateTime(uint32(p.PID)); !ok {
			t.Fatal("missing process creation time")
		}
	}
	return p
}

func take[T any](t *testing.T, c <-chan T) T {
	t.Helper()
	select {
	case value := <-c:
		return value
	case <-time.After(3 * time.Second):
		t.Fatal("timed out")
	}
	panic("unreachable")
}

type desktop struct {
	uihost.UIHost
	events    chan protocol.Event
	quit      chan struct{}
	open      func(context.Context, uihost.OpenDialogOptions) (string, error)
	listeners map[string]func(...any)
	probe     func()
}

func (d *desktop) EventsOn(_ context.Context, name string, fn func(...any)) func() {
	d.listeners[name] = fn
	return func() {}
}
func (d *desktop) EventsEmit(_ context.Context, name string, args ...any) {
	if name == "reims:ui-ping" {
		if d.probe != nil {
			d.probe()
		} else {
			d.listeners["reims:ui-pong"]()
		}
		return
	}
	d.events <- protocol.Event{Name: name, Args: args}
}
func (d *desktop) Quit(context.Context)            { close(d.quit) }
func (d *desktop) WindowHide(context.Context)      {}
func (d *desktop) WindowReloadApp(context.Context) {}
func (d *desktop) OpenFileDialog(ctx context.Context, o uihost.OpenDialogOptions) (string, error) {
	return d.open(ctx, o)
}

func shell() (*uishell.Shell, *desktop) {
	d := &desktop{events: make(chan protocol.Event, 128), quit: make(chan struct{}), listeners: map[string]func(...any){}}
	return &uishell.Shell{Host: d, Emit: d.EventsEmit}, d
}

type testApp struct {
	*app.App
	connection uihost.Connection
}

func (a *testApp) PickFile(title, pattern string) (string, error) {
	return a.connection.Current().OpenFileDialog(uihost.OpenDialogOptions{Title: title, Filters: uihost.Filters(pattern)})
}

type fixture struct {
	Bridge
	testApp
	ui      *uishell.Shell
	native  *desktop
	rpc     *proxy.App
	revoked chan struct{}
}

func setup(t *testing.T) *fixture {
	f := &fixture{revoked: make(chan struct{})}
	f.ui, f.native = shell()
	f.App = &app.App{}
	f.AttachUI = func(h uihost.UIHost) {
		revoked := f.revoked
		f.connection.Replace(t.Context(), h, func() { close(revoked) })
	}
	return f
}

func (f *fixture) connect(t *testing.T, api bindings, handler http.Handler, policy func(context.Context) bool) {
	t.Helper()
	if policy == nil {
		policy = func(context.Context) bool { return false }
	}
	if handler == nil {
		handler = f.App.PluginAssetHandler()
	}
	hooks := app.Lifecycle{DetachUI: f.connection.DetachUI, OnBeforeClose: policy}
	var token coreipc.Token
	token.Generate()
	l, err := f.listen(token, self(t), api, handler, hooks)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	accepted := make(chan error, 1)
	go func() { _, err := l.Accept(); accepted <- err }()
	f.rpc, err = f.ui.Connect(t.Context(), uishell.Credentials{Endpoint: l.Endpoint(), Token: token, Core: self(t)})
	if err != nil {
		t.Fatal(err)
	}
	if err = take(t, accepted); err != nil {
		t.Fatal(err)
	}
	f.ui.Startup(t.Context())
	ui := f.ui
	t.Cleanup(func() { ui.Close(); f.DetachUI() })
}

func (f *fixture) ready(t *testing.T) {
	t.Helper()
	if err := f.ui.Ready(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestAttachmentNotificationFollowsPublication(t *testing.T) {
	f := setup(t)
	published := make(chan bool, 1)
	f.OnAttached = func() {
		v := f.active.Load()
		published <- v != nil && v.attached.Load() && f.connection.Current().IsAlive()
	}
	f.connect(t, &f.testApp, nil, nil)
	if !take(t, published) {
		t.Fatal("attachment notification preceded session or remote host publication")
	}
}

func TestReadyAndBindings(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	f.EventsEmit(ctx, "reims:tray-select-vm", "first")
	f.connect(t, &f.testApp, nil, nil)
	f.EventsEmit(ctx, "reims:tray-select-vm", "second")
	f.ready(t)
	var state bool
	var actions []string
	for range 3 {
		e := take(t, f.native.events)
		switch e.Name {
		case protocol.StateChanged:
			state = e.Args[0] == true
		case "reims:tray-select-vm":
			actions = append(actions, e.Args[0].(string))
		}
	}
	if !state || fmt.Sprint(actions) != "[first second]" {
		t.Fatalf("state=%t actions=%q", state, actions)
	}
	f.EventsEmit(ctx, "reims:log", "line", true)
	if e := take(t, f.native.events); e.Name != "reims:log" || fmt.Sprint(e.Args) != "[line true]" {
		t.Fatal(e)
	}
	theme := make(chan any, 1)
	off := f.connection.Current().EventsOn("reims:theme", func(args ...any) { theme <- args[0] })
	defer off()
	f.native.listeners["reims:theme"]("dark")
	if take(t, theme) != "dark" {
		t.Fatal("missing frontend event")
	}
	if got := f.rpc.GetPluginSettings("test", ""); got == nil || len(got) != 0 {
		t.Fatalf("settings: %v", got)
	}
	if err := f.rpc.CancelTask("missing"); err == nil || err.Error() != f.App.CancelTask("missing").Error() {
		t.Fatal(err)
	}
	if _, ok := dispatch["PluginAssetHandler"]; ok {
		t.Fatal("published local handler")
	}
	for _, bad := range []string{"null", "[]", "[42,1]", "[1,2,3]"} {
		if _, err := dispatch["PickFile"](&f.testApp, json.RawMessage(bad)); err == nil {
			t.Fatal("accepted", bad)
		}
	}
}

func TestReentrantDialog(t *testing.T) {
	f := setup(t)
	entered, release := make(chan struct{}), make(chan struct{})
	f.native.open = func(ctx context.Context, o uihost.OpenDialogOptions) (string, error) {
		close(entered)
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-release:
		}
		return o.Title + o.Filters[0].Pattern, nil
	}
	f.connect(t, &f.testApp, nil, nil)
	f.ready(t)
	result := make(chan error, 11)
	start := time.Now()
	go func() {
		got, err := f.rpc.PickFile("disk", "*.img")
		if err == nil && got != "disk*.img" {
			err = fmt.Errorf("bad dialog result %q", got)
		}
		result <- err
	}()
	take(t, entered)
	for range 10 {
		go func() {
			if v := f.rpc.GetPluginSettings("p", "vm"); v == nil {
				result <- errors.New("query failed")
				return
			}
			result <- nil
		}()
	}
	for range 10 {
		if err := take(t, result); err != nil {
			t.Fatal(err)
		}
	}
	close(release)
	if err := take(t, result); err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(start)
	t.Log("dialog and ten queries", elapsed)
	if elapsed >= 200*time.Millisecond {
		t.Fatal(elapsed)
	}
}

// Occupy every ordinary UI worker. The dialog from a binding must still
// acquire a callback slot independently of the ordinary request backlog.
func TestDialogUsesReservedSlot(t *testing.T) {
	f := setup(t)
	const workers = 32
	entered := make(chan struct{}, workers)
	release := make(chan struct{})
	defer close(release)
	f.native.open = func(ctx context.Context, o uihost.OpenDialogOptions) (string, error) {
		if o.Title == "callback" {
			return "reserved", nil
		}
		entered <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
		}
		return "", nil
	}
	f.connect(t, &f.testApp, nil, nil)
	f.ready(t)
	conn := f.active.Load().conn
	for range workers {
		go func() { _ = conn.Call(t.Context(), "ui/OpenFileDialog", uihost.OpenDialogOptions{}, nil) }()
	}
	for range workers {
		take(t, entered)
	}
	done := make(chan string, 1)
	go func() { v, _ := f.rpc.PickFile("callback", ""); done <- v }()
	if got := take(t, done); got != "reserved" {
		t.Fatal(got)
	}
}

func TestDialogCancellation(t *testing.T) {
	f := setup(t)
	started, canceled := make(chan struct{}), make(chan struct{})
	f.native.open = func(ctx context.Context, _ uihost.OpenDialogOptions) (string, error) {
		close(started)
		<-ctx.Done()
		close(canceled)
		return "late", nil
	}
	f.connect(t, &f.testApp, nil, nil)
	f.ready(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := f.OpenFileDialog(ctx, uihost.OpenDialogOptions{}); done <- err }()
	take(t, started)
	cancel()
	if err := take(t, done); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	take(t, canceled)
	if f.rpc.GetPluginSettings("", "") == nil {
		t.Fatal("cancellation closed the session")
	}
}

func TestDisconnectRevokesPendingUI(t *testing.T) {
	f := setup(t)
	entered, stopped := make(chan struct{}), make(chan struct{})
	f.native.open = func(ctx context.Context, _ uihost.OpenDialogOptions) (string, error) {
		close(entered)
		<-ctx.Done()
		close(stopped)
		return "late", nil
	}
	f.connect(t, &f.testApp, nil, nil)
	f.ready(t)
	session := f.connection.Current()
	id := session.PromptID("confirm", 1)
	elevation := session.PromptID("elevate", 2)
	pending := make(chan error, 1)
	go func() { _, err := f.rpc.PickFile("dialog", ""); pending <- err }()
	take(t, entered)
	f.EventsEmit(t.Context(), "reims:confirm-request", id)
	for take(t, f.native.events).Name != "reims:confirm-request" {
	}
	f.ui.Close()
	if err := take(t, pending); !errors.Is(err, uihost.ErrDetached) {
		t.Fatal(err)
	}
	take(t, f.revoked)
	take(t, stopped)
	for _, id := range []string{id, elevation} {
		if err := f.connection.Reply(id, func() { t.Error("stale grant") }); !errors.Is(err, uihost.ErrDetached) {
			t.Fatal(err)
		}
	}
	if _, err := session.OpenFileDialog(uihost.OpenDialogOptions{}); !errors.Is(err, uihost.ErrDetached) {
		t.Fatal(err)
	}
}

func TestClosePolicy(t *testing.T) {
	for _, mode := range []string{"detach", "quit_core", "user-tray", "user-quit", "veto"} {
		t.Run(mode, func(t *testing.T) {
			f := setup(t)
			var asked atomic.Int32
			quit := make(chan struct{})
			f.QuitCore = func() { close(quit) }
			called := make(chan struct{}, 1)
			f.connect(t, &f.testApp, nil, func(ctx context.Context) bool {
				asked.Add(1)
				called <- struct{}{}
				if mode == "user-tray" {
					f.WindowHide(ctx)
					return true
				}
				return mode == "veto"
			})
			f.ready(t)
			switch mode {
			case "detach":
				f.DetachUI()
			case "quit_core":
				f.Quit(t.Context())
			default:
				if !f.ui.BeforeClose(t.Context()) {
					t.Fatal("user close not deferred")
				}
				take(t, called)
				if mode == "veto" {
					f.DetachUI()
				}
			}
			take(t, f.native.quit)
			if f.ui.BeforeClose(t.Context()) {
				t.Fatal("second close blocked")
			}
			f.ui.Close()
			take(t, f.revoked)
			if mode == "quit_core" || mode == "user-quit" {
				take(t, quit)
			} else {
				select {
				case <-quit:
					t.Fatal("unexpected Core quit")
				default:
				}
			}
			if mode == "detach" && asked.Load() != 0 || mode != "detach" && asked.Load() != 1 {
				t.Fatal("recursive close", asked.Load())
			}
		})
	}
}

// Run the UI end in a separate process. Secrets travel over stdin only.
func TestDesktopChild(t *testing.T) {
	if os.Getenv("REIMS_TEST_DESKTOP_CHILD") != "1" {
		t.Skip("subprocess only")
	}
	if os.Args[len(os.Args)-1] != "--desktop-ui" {
		t.Fatal("missing view role")
	}
	var credentials uishell.Credentials
	if err := json.NewDecoder(os.Stdin).Decode(&credentials); err != nil {
		t.Fatal(err)
	}
	ui, d := shell()
	d.open = func(_ context.Context, o uihost.OpenDialogOptions) (string, error) { return o.Title, nil }
	p, err := ui.Connect(t.Context(), credentials)
	if err != nil {
		t.Fatal(err)
	}
	defer ui.Close()
	ui.Startup(t.Context())
	if err = ui.Ready(t.Context()); err != nil {
		t.Fatal(err)
	}
	if take(t, d.events).Name != protocol.StateChanged {
		t.Fatal("missing snapshot")
	}
	if got, err := p.PickFile("child", ""); got != "child" || err != nil {
		t.Fatal(got, err)
	}
	if p.GetLicenseTexts().License != "test-license" {
		t.Fatal("missing Core result")
	}
}

func TestDesktopProcess(t *testing.T) {
	f := setup(t)
	defer f.connection.DetachUI()
	app.RegisterLicenseTexts("test-license", "")
	defer app.RegisterLicenseTexts("", "")
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := executil.CommandHidden(ctx, os.Args[0], "-test.run=^TestDesktopChild$", "--", "--desktop-ui")
	cmd.Env = append(os.Environ(), "REIMS_TEST_DESKTOP_CHILD=1")
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	expected := coreipc.Peer{PID: cmd.Process.Pid}
	if runtime.GOOS == "windows" {
		expected.CreateTime100ns, _ = host.ProcessCreateTime(uint32(expected.PID))
	}
	var token coreipc.Token
	token.Generate()
	l, err := f.listen(token, expected, &f.testApp, http.NotFoundHandler(), app.Lifecycle{DetachUI: f.connection.DetachUI, OnBeforeClose: func(context.Context) bool { return false }})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	stop := context.AfterFunc(ctx, func() { l.Close() })
	defer stop()
	err = json.NewEncoder(in).Encode(uishell.Credentials{Endpoint: l.Endpoint(), Token: token, Core: self(t)})
	in.Close()
	if err != nil {
		t.Fatal(err)
	}
	c, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err = cmd.Wait(); err != nil {
		t.Fatalf("child: %v %s", err, output.String())
	}
	take(t, f.revoked)
}
