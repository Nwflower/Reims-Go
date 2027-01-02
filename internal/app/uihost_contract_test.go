package app

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/uihost"
)

func TestUIHostRemoteContract(t *testing.T) {
	app := reflect.TypeFor[*App]()
	if err := uihost.ValidateRemoteBindingSignatures(app); err != nil {
		t.Fatal(err)
	}
	remote := uihost.RemoteAppMethods()
	if app.NumMethod() != 185 || len(remote) != 184 || !slices.Equal(uihost.NonRemoteAppMethods(), []string{"PluginAssetHandler"}) {
		t.Fatalf("unexpected binding surface: %d methods, %d remote", app.NumMethod(), len(remote))
	}
	// Exercise encoding/json as well as the recursive signature check, which
	// inspects the element types hidden behind nil slices and pointers.
	for _, name := range remote {
		m, _ := app.MethodByName(name)
		check := func(v reflect.Type) {
			raw, err := json.Marshal(reflect.Zero(v).Interface())
			if err != nil {
				t.Fatalf("%s: marshal %s: %v", name, v, err)
			}
			if err := json.Unmarshal(raw, reflect.New(v).Interface()); err != nil {
				t.Fatalf("%s: unmarshal %s: %v", name, v, err)
			}
		}
		for i := 1; i < m.Type.NumIn(); i++ {
			check(m.Type.In(i))
		}
		if m.Type.NumOut() > 0 && m.Type.Out(0) != reflect.TypeFor[error]() {
			check(m.Type.Out(0))
		}
	}
}

type contractUI struct {
	uihost.UIHost
	wait func(context.Context) (string, error)
	emit func(string, ...any)
	on   func(string, func(...any)) func()
}

func (u contractUI) Quit(context.Context)                                   {}
func (u contractUI) WindowUnminimise(context.Context)                       {}
func (u contractUI) WindowShow(context.Context)                             {}
func (u contractUI) EventsEmit(_ context.Context, name string, data ...any) { u.emit(name, data...) }
func (u contractUI) EventsOn(_ context.Context, name string, f func(...any)) func() {
	return u.on(name, f)
}
func (u contractUI) OpenFileDialog(ctx context.Context, _ uihost.OpenDialogOptions) (string, error) {
	return u.wait(ctx)
}
func (u contractUI) OpenDirectoryDialog(ctx context.Context, _ uihost.OpenDialogOptions) (string, error) {
	return u.wait(ctx)
}
func (u contractUI) SaveFileDialog(ctx context.Context, _ uihost.SaveDialogOptions) (string, error) {
	return u.wait(ctx)
}
func (u contractUI) ClipboardGetText(ctx context.Context) (string, error) { return u.wait(ctx) }
func (u contractUI) ClipboardSetText(ctx context.Context, _ string) error {
	_, err := u.wait(ctx)
	return err
}

func awaitUI[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(2 * time.Second):
		t.Fatal("UI operation hung")
		panic("unreachable")
	}
}

func assertUIUnlocked(t *testing.T, a *App) {
	t.Helper()
	for name, mu := range map[string]*sync.Mutex{
		"app": &a.mu, "config": &a.configMu, "selection": &a.selectionMu, "plugin lifecycle": &a.shell.pluginLifecycleMu,
	} {
		if !mu.TryLock() {
			t.Fatalf("%s lock held while waiting for UI input", name)
		}
		mu.Unlock()
	}
	release, err := config.LockForMigration(i18n.EnUS)
	if err != nil {
		t.Fatalf("data root locked during UI interaction: %v", err)
	}
	release()
}

func TestUIHostDiscardLateReplies(t *testing.T) {
	t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(t.TempDir(), "location.json"))
	for name, request := range map[string]func(*App) (string, error){
		"pick":      func(a *App) (string, error) { return a.PickFile("Open", "*.txt") },
		"directory": func(a *App) (string, error) { return a.PickDirectory("Open") },
		"guest":     func(a *App) (string, error) { return a.DeliverFileToGuest("vm") },
		"save":      func(a *App) (string, error) { return a.ui.Current().SaveFileDialog(uihost.SaveDialogOptions{}) },
		"read":      func(a *App) (string, error) { _, err := a.TypeClipboard("", "vm"); return "", err },
		"write":     func(a *App) (string, error) { return "", a.ui.Current().ClipboardSetText("copy") },
	} {
		t.Run(name, func(t *testing.T) {
			entered := make(chan context.Context, 1)
			release := make(chan struct{})
			returned := make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			a := &App{ctx: t.Context()}
			attachUI(a, a.ctx, contractUI{wait: func(ctx context.Context) (string, error) {
				entered <- ctx
				<-release // Like a native picker, ignore cancellation until dismissed.
				close(returned)
				return "late reply", nil
			}})
			result := make(chan error, 1)
			go func() {
				value, err := request(a)
				if value != "" {
					t.Errorf("unexpected result %q", value)
				}
				result <- err
			}()
			ctx := awaitUI(t, entered)
			assertUIUnlocked(t, a)
			a.ui.DetachUI()
			if err := awaitUI(t, result); !errors.Is(err, uihost.ErrDetached) || ctx.Err() == nil {
				t.Fatalf("disconnect: err=%v, ctx=%v", err, ctx.Err())
			}
			unblock()
			awaitUI(t, returned)
			if value, err := request(a); !errors.Is(err, uihost.ErrDetached) || value != "" {
				t.Fatalf("detached request returned %q, %v", value, err)
			}
		})
	}
}

func TestUIHostConfirmDisconnect(t *testing.T) {
	t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(t.TempDir(), "location.json"))
	for _, disconnect := range []string{"detach", "context", "shutdown"} {
		t.Run(disconnect, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			a := &App{ctx: ctx, cfg: config.Default()}
			prompts := make(chan ConfirmPrompt, 1)
			attachUI(a, ctx, contractUI{emit: func(name string, data ...any) {
				if name == "reims:confirm-request" {
					prompts <- data[0].(ConfirmPrompt)
				}
			}})
			type answer struct {
				ConfirmResolution
				err error
			}
			request := func() <-chan answer {
				results := make(chan answer, 1)
				go func() {
					res, err := a.requestHostConfirm(context.Background(), nil, nil, "test.plugin", ConfirmPrompt{Kind: "protected_phase"})
					results <- answer{res, err}
				}()
				return results
			}
			done := request()
			prompt := awaitUI(t, prompts)
			assertUIUnlocked(t, a)
			switch disconnect {
			case "context":
				cancel()
			case "shutdown":
				a.shutdown(ctx)
			default:
				a.ui.DetachUI()
			}
			if res := awaitUI(t, done); res.Approved || !errors.Is(res.err, uihost.ErrDetached) {
				t.Fatalf("pending request was not canceled: %+v", res)
			}
			if err := a.ResolveConfirmRequest(prompt.ID, true, 30, true); err == nil {
				t.Fatal("accepted stale confirmation")
			}
			if res := awaitUI(t, request()); res.Approved || !errors.Is(res.err, uihost.ErrDetached) {
				t.Fatal("accepted request after disconnect")
			}
		})
	}
}

func TestUIHostSubscriptions(t *testing.T) {
	canceled := make(chan string, 4)
	callbacks := make(map[string]func(...any))
	calls := 0
	a := &App{ctx: t.Context()}
	attachUI(a, a.ctx, contractUI{
		on: func(name string, f func(...any)) func() {
			callbacks[name] = f
			return func() { canceled <- name }
		},
		emit: func(string, ...any) { calls++ },
	})
	cancel := a.ui.Current().EventsOn("test", func(...any) { calls++ })
	callbacks["test"]()
	cancel()
	cancel()
	callbacks["test"]()
	a.bindGuideEvents()
	a.startUIHealthWatchdog(a.ctx)
	a.emitStateChanged()
	a.ui.DetachUI()
	if len(canceled) != 4 {
		t.Fatalf("detach returned after only %d of 4 unsubscriptions", len(canceled))
	}
	a.ui.DetachUI()
	a.emitStateChanged()
	callbacks["reims:theme"]("dark")
	callbacks["reims:ui-pong"]()
	for range 4 {
		delete(callbacks, awaitUI(t, canceled))
	}
	if len(callbacks) != 0 || calls != 2 || a.shell.themeMode != "" {
		t.Fatalf("callbacks survived detach: %v, %d calls", callbacks, calls)
	}
	if err := a.OpenURL("https://example.com"); !errors.Is(err, uihost.ErrDetached) {
		t.Fatalf("detached browser: %v", err)
	}
}

func TestUIHostHandoffRollback(t *testing.T) {
	a, d, req := newNativeTestApp(t)
	d.otherState = "suspended"
	req.SpawnAgent = nativeHelperSpawner(t, "ack", func(map[string]string) { a.ui.DetachUI() })
	if err := a.StartVMNativeMode(d.ID(), "linux"); !errors.Is(err, uihost.ErrDetached) {
		t.Fatalf("handoff without a UI: %v", err)
	}
	checkNativeRollback(t, a)
	if err := (*uihost.Session)(nil).Quit(); !errors.Is(err, uihost.ErrDetached) {
		t.Fatal(err)
	}
}

func TestUIHostQueuedApproval(t *testing.T) {
	for _, kind := range []string{"confirm", "elevate"} {
		t.Run(kind, func(t *testing.T) {
			e := newElevateTestEnv(t)
			a := e.app
			attachUI(a, t.Context(), contractUI{emit: func(string, ...any) {}})
			queued := make(chan struct{})
			resume := make(chan struct{})
			result := make(chan error, 1)
			// Hold the dispatch callback until cancellation is visible. The reply
			// has already reached its buffered channel when the UI goes away.
			hold := func(err error) {
				if err != nil {
					t.Errorf("resolve: %v", err)
				}
				close(queued)
				<-resume
			}
			if kind == "confirm" {
				a.confirm.emit = func(p ConfirmPrompt) { hold(a.ResolveConfirmRequest(p.ID, true, 30, false)) }
				go func() {
					res, err := a.requestHostConfirm(t.Context(), nil, nil, e.plugin, ConfirmPrompt{Kind: "protected_phase"})
					if res.Approved {
						t.Error("consumed a stale approval")
					}
					result <- err
				}()
			} else {
				a.hostAPI.elevateEmit = func(p ElevationPrompt) { hold(a.ResolveElevationRequest(p.ID, true)) }
				go func() { _, err := e.request(t.Context(), e.plugin, host.ElevateHyperVEnable); result <- err }()
			}
			awaitUI(t, queued)
			detached := make(chan struct{})
			go func() { a.ui.DetachUI(); close(detached) }()
			awaitUI(t, a.ui.Current().Done())
			close(resume)
			awaitUI(t, detached)
			if err := awaitUI(t, result); !errors.Is(err, uihost.ErrDetached) || e.runs.Load() != 0 {
				t.Fatalf("result %v runs %d", err, e.runs.Load())
			}
		})
	}
}

func TestUIHostDisconnectInsideDispatch(t *testing.T) {
	a := &App{ctx: t.Context()}
	attachUI(a, t.Context(), contractUI{emit: func(name string, data ...any) {
		if name != "reims:confirm-request" {
			return
		}
		p := data[0].(ConfirmPrompt)
		if err := a.ResolveConfirmRequest(p.ID, true, 30, false); err != nil {
			t.Error(err)
		}
		a.ui.DetachUI()
	}})
	done := make(chan error, 1)
	go func() {
		res, err := a.requestHostConfirm(t.Context(), nil, nil, "test.plugin", ConfirmPrompt{})
		if res.Approved {
			t.Error("accepted approval after inline disconnect")
		}
		done <- err
	}()
	if err := awaitUI(t, done); !errors.Is(err, uihost.ErrDetached) {
		t.Fatal(err)
	}
}

func TestUIHostCommitAfterDetach(t *testing.T) {
	e := newElevateTestEnv(t)
	a := e.app
	attachUI(a, t.Context(), contractUI{emit: func(string, ...any) {}})
	a.confirm.emit = func(p ConfirmPrompt) { _ = a.ResolveConfirmRequest(p.ID, true, 30, false) }
	res, err := a.requestHostConfirm(t.Context(), nil, nil, e.plugin, ConfirmPrompt{Kind: "protected_phase"})
	if err != nil || !res.Approved {
		t.Fatalf("approval: %+v %v", res, err)
	}
	// Disconnect after consuming a real answer, before committing either action.
	e.answer(true)
	a.hostAPI.elevateDismiss = func(string) { a.ui.DetachUI() }
	if _, err = e.request(t.Context(), e.plugin, host.ElevateHyperVEnable); !errors.Is(err, uihost.ErrDetached) || e.runs.Load() != 0 {
		t.Fatalf("result %v runs %d", err, e.runs.Load())
	}
	attachUI(a, t.Context(), contractUI{emit: func(string, ...any) {}})
	if _, err = a.grantProtectedPhaseForUI(nil, e.plugin, "vm", driver.PhaseInstaller, 30, false, nil, res.uiGen, 0); !errors.Is(err, uihost.ErrDetached) {
		t.Fatalf("stale grant: %v", err)
	}
	if len(a.confirm.protectedPhaseGrants) != 0 {
		t.Fatal("stale grant was published")
	}
}

func TestUIHostApprovalDuringReplacement(t *testing.T) {
	e := newElevateTestEnv(t)
	a := e.app
	oldCtx, cancelOld := context.WithCancel(t.Context())
	defer cancelOld()
	closing := make(chan struct{})
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	attachUI(a, oldCtx, contractUI{on: func(string, func(...any)) func() {
		return func() { close(closing); <-release }
	}})
	old := a.ui.Current()
	old.EventsOn("hold", func(...any) {})
	watchDone := make(chan struct{})
	go func() { old.Watch(t.Context(), watchdog(a, old)); close(watchDone) }()
	confirms := make(chan ConfirmPrompt, 1)
	elevations := make(chan ElevationPrompt, 1)
	a.confirm.emit = func(p ConfirmPrompt) { confirms <- p }
	a.hostAPI.elevateEmit = func(p ElevationPrompt) { elevations <- p }
	confirm := func() <-chan error {
		result := make(chan error, 1)
		go func() {
			res, err := a.requestHostConfirm(t.Context(), nil, nil, e.plugin, ConfirmPrompt{})
			if res.Approved && err != nil {
				t.Error("approval accompanied an error")
			}
			result <- err
		}()
		return result
	}
	first := confirm()
	elevated := make(chan error, 1)
	go func() { _, err := e.request(t.Context(), e.plugin, host.ElevateHyperVEnable); elevated <- err }()
	p, q := awaitUI(t, confirms), awaitUI(t, elevations)
	replaced := make(chan struct{})
	go func() { attachUI(a, t.Context(), contractUI{}); close(replaced) }()
	// Replacement has invalidated the old window but cannot finish unregistering it.
	awaitUI(t, closing)
	awaitUI(t, watchDone)
	if a.ui.Current() != old || old.IsAlive() {
		t.Fatal("published new UI before old subscriptions drained")
	}
	if err := a.ResolveConfirmRequest(p.ID, true, 0, true); !errors.Is(err, uihost.ErrDetached) {
		t.Fatalf("stale confirmation: %v", err)
	}
	if err := a.ResolveElevationRequest(q.ID, true); !errors.Is(err, uihost.ErrDetached) {
		t.Fatalf("stale elevation: %v", err)
	}
	if err := awaitUI(t, first); !errors.Is(err, uihost.ErrDetached) {
		t.Fatalf("confirm: %v", err)
	}
	if err := awaitUI(t, elevated); !errors.Is(err, uihost.ErrDetached) || e.runs.Load() != 0 {
		t.Fatalf("elevate: %v, runs %d", err, e.runs.Load())
	}
	unblock()
	awaitUI(t, replaced)
	if current := a.ui.Current(); current.Generation() <= old.Generation() || !current.IsAlive() {
		t.Fatal("session not replaced")
	}
	second := confirm()
	next := awaitUI(t, confirms)
	cancelOld()
	old.DetachUI()
	if err := a.ResolveConfirmRequest(next.ID, true, 0, false); err != nil {
		t.Fatal(err)
	}
	if err := awaitUI(t, second); err != nil {
		t.Fatalf("old disconnect affected replacement: %v", err)
	}
}

func TestUIHostGrantRevokedBeforeUnsubscribe(t *testing.T) {
	a := &App{cfg: config.Default()}
	started, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	attachUI(a, t.Context(), contractUI{
		emit: func(string, ...any) {},
		on: func(string, func(...any)) func() {
			return func() { close(started); <-release }
		},
	})
	ui := a.ui.Current()
	ui.EventsOn("hold", func(...any) {})
	vm := driver.VMInfo{DriverID: driver.BuiltinReimsMacOSDriverID, Name: "guest"}
	const pluginID = "test.plugin"
	key := vm.Ref().Key()
	authorize := func() error {
		return a.authorizeProtectedPhase(t.Context(), nil, pluginID, vm, driver.PhaseInstaller, true, false)
	}
	if _, err := a.grantProtectedPhaseGuarded(nil, pluginID, key, driver.PhaseInstaller, 0, true, nil); err != nil {
		t.Fatal(err)
	}
	grant, ok := a.lookupProtectedPhaseGrant(pluginID, key)
	if !ok || grant.uiGen != ui.Generation() || authorize() != nil {
		t.Fatalf("missing live grant: %+v", grant)
	}
	detached := make(chan struct{})
	go func() { a.ui.DetachUI(); close(detached) }()
	awaitUI(t, started)
	a.confirm.mu.Lock()
	remaining := len(a.confirm.protectedPhaseGrants)
	a.confirm.mu.Unlock()
	if remaining != 0 {
		t.Fatal("grant still published inside unsubscribe")
	}
	if err := authorize(); !errors.Is(err, uihost.ErrDetached) {
		t.Fatalf("grant reused while unsubscribing: %v", err)
	}
	unblock()
	awaitUI(t, detached)
}

func TestUIHostStaleGrantCannotAuthorize(t *testing.T) {
	// Isolate the use-time check from the normal disconnect sweep.
	a := &App{cfg: config.Default()}
	ui := contractUI{emit: func(string, ...any) {}}
	a.ui.Replace(t.Context(), ui, nil)
	vm := driver.VMInfo{DriverID: driver.BuiltinReimsMacOSDriverID, Name: "guest"}
	key := vm.Ref().Key()
	for _, id := range []string{"authorize", "lookup"} {
		if _, err := a.grantProtectedPhaseGuarded(nil, id, key, driver.PhaseInstaller, 30, false, nil); err != nil {
			t.Fatal(err)
		}
	}
	attachUI(a, t.Context(), ui)
	if err := a.authorizeProtectedPhase(t.Context(), nil, "authorize", vm, driver.PhaseInstaller, true, false); !errors.Is(err, uihost.ErrDetached) {
		t.Fatalf("old generation authorized access: %v", err)
	}
	if _, ok := a.lookupProtectedPhaseGrant("lookup", key); ok {
		t.Fatal("stale grant remains visible after replacement")
	}
}

func checkUIReentry(t *testing.T, run func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { run(); close(done) }()
	select {
	case <-done:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("synchronous UI reentry did not return within 200 ms")
	}
}

func TestUIHostUnsubscribeReentersDetach(t *testing.T) {
	for _, mode := range []string{"detach", "replace", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			var c uihost.Connection
			calls := 0
			c.Replace(t.Context(), contractUI{on: func(string, func(...any)) func() {
				s := c.Current()
				return func() {
					calls++
					c.DetachUI()
					s.DetachUI()
				}
			}}, nil)
			old := c.Current()
			cancel := old.EventsOn("test", func(...any) {})
			checkUIReentry(t, func() {
				switch mode {
				case "detach":
					c.DetachUI()
				case "replace":
					c.Replace(t.Context(), contractUI{}, nil)
				case "cancel":
					cancel()
				}
				cancel()
			})
			if calls != 1 || old.IsAlive() || (mode == "replace" && !c.Current().IsAlive()) {
				t.Fatalf("unsubscribe calls=%d, old alive=%v", calls, old.IsAlive())
			}
		})
	}
}

func TestUIHostRegistrationReentersDetach(t *testing.T) {
	var c uihost.Connection
	var calls, stopped int
	c.Replace(t.Context(), contractUI{on: func(_ string, f func(...any)) func() {
		f()
		f() // Already detached. This callback must not be delivered.
		return func() { stopped++ }
	}}, nil)
	old := c.Current()
	checkUIReentry(t, func() {
		cancel := old.EventsOn("test", func(...any) {
			calls++
			c.DetachUI()
			old.DetachUI()
		})
		cancel()
		c.Replace(t.Context(), contractUI{}, nil)
	})
	if calls != 1 || stopped != 1 || old.IsAlive() || !c.Current().IsAlive() {
		t.Fatalf("callbacks=%d unsubscribe=%d old alive=%v", calls, stopped, old.IsAlive())
	}
}
