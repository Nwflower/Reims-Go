package app

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/control"
	"github.com/Nwflower/reims-go/internal/dataroot"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/plugin"
)

func TestRequireLifecycleServiceExplicitUnavailableReasons(t *testing.T) {
	cases := []struct {
		name       string
		setup      func(*App)
		wantReason string
	}{
		{
			name:       "not_initialized",
			setup:      func(a *App) {},
			wantReason: "not_initialized",
		},
		{
			name:       "setup_required",
			setup:      func(a *App) { a.needsSetup = true },
			wantReason: "setup_required",
		},
		{
			name:       "read_only",
			setup:      func(a *App) { a.root = dataroot.Status{ReadOnly: true} },
			wantReason: "read_only",
		},
		{
			name:       "reloading",
			setup:      func(a *App) { a.shell.pluginsReloading = true },
			wantReason: "reloading",
		},
		{
			name:       "migrating",
			setup:      func(a *App) { a.shell.migratingData = true },
			wantReason: "migrating",
		},
		{
			name:       "shutting_down",
			setup:      func(a *App) { a.shell.shuttingDown = true },
			wantReason: "shutting_down",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := &App{cfg: config.Default()}
			tc.setup(a)
			svc, err := a.requireLifecycleService()
			if svc != nil {
				t.Fatalf("expected nil lifecycle service, got %v", svc)
			}
			if !errors.Is(err, ErrServiceUnavailable) {
				t.Fatalf("err = %v, want ErrServiceUnavailable", err)
			}
			var uerr *ServiceUnavailableError
			if !errors.As(err, &uerr) || uerr.Reason != tc.wantReason {
				t.Fatalf("reason = %+v, want %q", uerr, tc.wantReason)
			}
		})
	}
}

func TestLegacyBypassPathsReturnErrServiceUnavailable(t *testing.T) {
	a := &App{cfg: &config.Config{DataRoot: t.TempDir()}}

	if _, err := a.listVMsInternal(context.Background()); !errors.Is(err, ErrServiceUnavailable) {
		t.Fatalf("listVMsInternal err = %v, want ErrServiceUnavailable", err)
	}
	if _, err := a.resolveVMInfo("", "demo"); !errors.Is(err, ErrServiceUnavailable) {
		t.Fatalf("resolveVMInfo err = %v, want ErrServiceUnavailable", err)
	}
	if _, err := a.ReadVMLogs("", "demo", false); !errors.Is(err, ErrServiceUnavailable) {
		t.Fatalf("ReadVMLogs err = %v, want ErrServiceUnavailable", err)
	}
	if _, err := a.GetVMDetail("demo"); !errors.Is(err, ErrServiceUnavailable) {
		t.Fatalf("GetVMDetail err = %v, want ErrServiceUnavailable", err)
	}
	if err := a.EnterRecovery("demo"); !errors.Is(err, ErrServiceUnavailable) {
		t.Fatalf("EnterRecovery err = %v, want ErrServiceUnavailable", err)
	}
	if _, err := a.AttachInstaller("demo", ""); !errors.Is(err, ErrServiceUnavailable) {
		t.Fatalf("AttachInstaller err = %v, want ErrServiceUnavailable", err)
	}
	if err := a.FinishInstall("demo"); !errors.Is(err, ErrServiceUnavailable) {
		t.Fatalf("FinishInstall err = %v, want ErrServiceUnavailable", err)
	}
	if err := a.UpgradeDiskToNVMe("demo"); !errors.Is(err, ErrServiceUnavailable) {
		t.Fatalf("UpgradeDiskToNVMe err = %v, want ErrServiceUnavailable", err)
	}
	if _, err := a.networkRunningVMs(context.Background()); err == nil || !errors.Is(err, ErrServiceUnavailable) {
		t.Fatalf("networkRunningVMs err = %v, want wrapped ErrServiceUnavailable", err)
	}
}

func TestControlSessionGenerationIsolationAcrossReload(t *testing.T) {
	root1 := t.TempDir()
	mgr1, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: root1, HostVersion: "0.3.0"})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr1.Close()

	root2 := t.TempDir()
	mgr2, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: root2, HostVersion: "0.3.0"})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr2.Close()

	a := &App{
		cfg:       &config.Config{DataRoot: root1},
		pluginMgr: mgr1,
	}
	a.shell.controlGen = 1

	// Bind an existing control session to generation 1.
	sessCtx := control.WithSession(context.Background(), "sess-gen-1")
	_, _ = a.handleControlRequest(sessCtx, "test.plugin", "mcp", json.RawMessage(`{}`))

	a.mu.Lock()
	boundGen, ok := a.shell.controlSessionGens["sess-gen-1"]
	a.mu.Unlock()
	if !ok || boundGen != 1 {
		t.Fatalf("session boundGen = (%d, %v), want (1, true)", boundGen, ok)
	}

	// While reloading, both host and plugin channels return ErrHostNotReady.
	a.mu.Lock()
	a.shell.pluginsReloading = true
	a.mu.Unlock()
	if _, err := a.handleControlRequest(sessCtx, control.HostPluginID, control.ChannelAutoInstall, json.RawMessage(`{"action":"status"}`)); !errors.Is(err, control.ErrHostNotReady) {
		t.Fatalf("host request during reload err = %v, want ErrHostNotReady", err)
	}
	if _, err := a.handleControlRequest(sessCtx, "test.plugin", "mcp", json.RawMessage(`{}`)); !errors.Is(err, control.ErrHostNotReady) {
		t.Fatalf("plugin request during reload err = %v, want ErrHostNotReady", err)
	}

	// Reload via shutdownPlugins() -> controlGen bumps while preserving old
	// session bindings so stale connections are rejected instead of re-bound.
	a.shutdownPlugins()
	a.mu.Lock()
	a.pluginMgr = mgr2
	a.shell.controlGen++
	a.shell.pluginsReloading = false
	a.mu.Unlock()

	// Stale generation-1 session must be rejected by handleControlRequest instead
	// of dispatching onto generation 2.
	if _, err := a.handleControlRequest(sessCtx, "test.plugin", "mcp", json.RawMessage(`{}`)); !errors.Is(err, control.ErrHostNotReady) {
		t.Fatalf("stale session request after reload err = %v, want ErrHostNotReady", err)
	}

	// Ending the old session must drop its tracking entry without dispatching to mgr2.
	a.handleControlSessionEnd("sess-gen-1", []control.Target{{PluginID: "test.plugin", Channel: "mcp"}})
	a.mu.Lock()
	_, stillTracked := a.shell.controlSessionGens["sess-gen-1"]
	a.mu.Unlock()
	if stillTracked {
		t.Fatal("stale session tracking entry was not cleaned up on OnSessionEnd")
	}
}

func TestShutdownPreventsResurrectionAndCleansRebootWatchers(t *testing.T) {
	dataRoot := t.TempDir()
	cfg := config.Default()
	cfg.DataRoot = dataRoot

	var canceled bool
	a := &App{
		ctx: context.Background(),
		cfg: cfg,
	}
	a.vm.rebootWatchers = map[string]rebootWatcherEntry{
		driver.NewVMRef(driver.BuiltinReimsMacOSDriverID, "tahoe").Key(): {
			id:     1,
			cancel: func() { canceled = true },
		},
	}

	a.shutdown(context.Background())

	if !canceled {
		t.Fatal("rebootWatcher cancel was not called during shutdown")
	}
	a.mu.Lock()
	remainingWatchers := len(a.vm.rebootWatchers)
	shuttingDown := a.shell.shuttingDown
	inputDown := a.display.inputShuttingDown
	a.mu.Unlock()
	if remainingWatchers != 0 {
		t.Fatalf("remaining rebootWatchers = %d, want 0 (canonical key must be deleted)", remainingWatchers)
	}
	if !shuttingDown || !inputDown {
		t.Fatalf("shutdown flags = (shuttingDown=%v, inputShuttingDown=%v), want both true", shuttingDown, inputDown)
	}

	// Subsequent initPlugins / reloadPlugins / startPluginControlServer must not
	// resurrect pluginMgr or controlServer once shutdown has begun.
	a.initPlugins()
	a.reloadPlugins()
	a.startPluginControlServer()

	a.mu.Lock()
	mgr := a.pluginMgr
	srv := a.shell.controlServer
	a.mu.Unlock()
	if mgr != nil || srv != nil {
		t.Fatalf("shutdown did not prevent resurrection: pluginMgr=%v controlServer=%v", mgr, srv)
	}
	if _, err := a.handleControlRequest(context.Background(), "test.plugin", "mcp", json.RawMessage(`{}`)); !errors.Is(err, control.ErrHostShuttingDown) {
		t.Fatalf("control request after shutdown err = %v, want ErrHostShuttingDown", err)
	}
}

func TestCompleteSetupAndReopenReleaseLocksBeforeReload(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())
	root := t.TempDir()
	cfg := config.Default()
	cfg.DataRoot = root

	a := &App{
		cfg:        cfg,
		needsSetup: true,
		pollWake:   make(chan struct{}, 1),
	}
	if err := a.CompleteSetup(root); err != nil {
		t.Fatalf("CompleteSetup failed: %v", err)
	}
	if !a.selectionMu.TryLock() {
		t.Fatal("selectionMu remained locked after CompleteSetup")
	}
	a.selectionMu.Unlock()
	if !a.configMu.TryLock() {
		t.Fatal("configMu remained locked after CompleteSetup")
	}
	a.configMu.Unlock()

	// Install a plugin with a Deactivate hook that verifies selectionMu,
	// configMu, and location.lock are all unlocked DURING reloadPlugins().
	mgr, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: root, HostVersion: "0.3.0"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		a.mu.Lock()
		cur := a.pluginMgr
		a.mu.Unlock()
		if cur != nil {
			cur.Close()
		}
	})
	var hookRan bool
	var selectionFree, configFree, locationFree bool
	if err := mgr.Registry().Register(plugin.PluginDef{
		Manifest: plugin.Manifest{
			Schema:  1,
			ID:      "test.lockorder.probe",
			Version: "1.0.0",
			Name:    plugin.LocalizedText{EnUS: "Lock Order Probe"},
		},
		Source:  plugin.SourceBuiltin,
		Trust:   plugin.TrustOfficial,
		Desired: true,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			sc.OnDispose(func() {
				hookRan = true
				if a.selectionMu.TryLock() {
					selectionFree = true
					a.selectionMu.Unlock()
				}
				if a.configMu.TryLock() {
					configFree = true
					a.configMu.Unlock()
				}
				if release, lErr := config.LockForUse(a.locale()); lErr == nil {
					locationFree = true
					release()
				}
			})
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	mgr.Registry().Reconcile(context.Background())

	a.mu.Lock()
	a.pluginMgr = mgr
	a.root = dataroot.Status{Dir: root, ReadOnly: true}
	a.mu.Unlock()
	st, err := a.ReopenDataRoot(false)
	if err != nil || st.ReadOnly {
		t.Fatalf("ReopenDataRoot = (%+v, %v), want writable", st, err)
	}
	if !hookRan {
		t.Fatal("expected plugin OnDispose hook to run during ReopenDataRoot reload")
	}
	if !selectionFree || !configFree || !locationFree {
		t.Fatalf("locks held during reloadPlugins: selectionFree=%v configFree=%v locationFree=%v", selectionFree, configFree, locationFree)
	}
}
