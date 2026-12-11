package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/control"
	"github.com/Nwflower/reims-go/internal/dataroot"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
	vmlifecycle "github.com/Nwflower/reims-go/internal/lifecycle"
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

	// Bind two sessions at accept time (one active, one completely idle before reload).
	a.handleControlSessionStart("sess-gen-1")
	a.handleControlSessionStart("sess-idle-gen-1")
	sessCtx := control.WithSession(context.Background(), "sess-gen-1")
	idleCtx := control.WithSession(context.Background(), "sess-idle-gen-1")

	a.mu.Lock()
	boundGen, ok := a.shell.controlSessionGens["sess-idle-gen-1"]
	a.mu.Unlock()
	if !ok || boundGen != 1 {
		t.Fatalf("idle session boundGen = (%d, %v), want (1, true)", boundGen, ok)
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
	// accept-time session bindings so stale connections cannot attach to gen 2.
	a.shutdownPlugins()
	a.mu.Lock()
	a.pluginMgr = mgr2
	a.shell.controlGen++
	a.shell.pluginsReloading = false
	a.mu.Unlock()

	// Both active and previously-idle gen-1 connections must be rejected on BOTH
	// plugin channels AND host channels.
	for _, ctx := range []context.Context{sessCtx, idleCtx} {
		if _, err := a.handleControlRequest(ctx, "test.plugin", "mcp", json.RawMessage(`{}`)); !errors.Is(err, control.ErrHostNotReady) {
			t.Fatalf("stale session plugin request err = %v, want ErrHostNotReady", err)
		}
		if _, err := a.handleControlRequest(ctx, control.HostPluginID, control.ChannelAutoInstall, json.RawMessage(`{"action":"status"}`)); !errors.Is(err, control.ErrHostNotReady) {
			t.Fatalf("stale session host request err = %v, want ErrHostNotReady", err)
		}
	}

	// OnSessionEnd followed by OnSessionClose drops tracking cleanly without touching mgr2.
	a.handleControlSessionEnd("sess-gen-1", []control.Target{{PluginID: "test.plugin", Channel: "mcp"}})
	a.handleControlSessionClose("sess-gen-1")
	a.handleControlSessionClose("sess-idle-gen-1")
	a.mu.Lock()
	remaining := len(a.shell.controlSessionGens)
	a.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("remaining controlSessionGens = %d, want 0", remaining)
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

// TestShutdownCancelsInFlightPluginInitAndDoesNotDeadlock verifies that if
// plugin initialization is blocked while holding pluginLifecycleMu, shutdown()
// cancels initCtx and closes the in-flight manager BEFORE waiting on
// pluginLifecycleMu so desktop shutdown never deadlocks.
func TestShutdownCancelsInFlightPluginInitAndDoesNotDeadlock(t *testing.T) {
	root := t.TempDir()
	mgr, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: root, HostVersion: "0.3.0"})
	if err != nil {
		t.Fatal(err)
	}
	var disposed bool
	if err := mgr.Registry().Register(plugin.PluginDef{
		Manifest: plugin.Manifest{
			Schema:  1,
			ID:      "test.inflight.init",
			Version: "1.0.0",
			Name:    plugin.LocalizedText{EnUS: "InFlight Init"},
		},
		Source:  plugin.SourceBuiltin,
		Trust:   plugin.TrustOfficial,
		Desired: true,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			sc.OnDispose(func() { disposed = true })
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	mgr.Registry().Reconcile(context.Background())

	a := &App{cfg: &config.Config{DataRoot: root}}
	initCtx, initCancel := context.WithCancel(context.Background())
	initEntered := make(chan struct{})
	initExited := make(chan struct{})

	go func() {
		defer close(initExited)
		a.shell.pluginLifecycleMu.Lock()
		defer a.shell.pluginLifecycleMu.Unlock()
		a.mu.Lock()
		a.shell.initCancel = initCancel
		a.shell.initPluginMgr = mgr
		a.mu.Unlock()
		close(initEntered)
		<-initCtx.Done()
		mgr.Close()
	}()

	<-initEntered

	shutdownDone := make(chan struct{})
	go func() {
		a.shutdown(context.Background())
		close(shutdownDone)
	}()

	select {
	case <-shutdownDone:
	case <-time.After(3 * time.Second):
		initCancel()
		t.Fatal("shutdown deadlocked waiting on pluginLifecycleMu held by in-flight init")
	}
	<-initExited
	if !disposed {
		t.Fatal("expected shutdown to close in-flight initPluginMgr")
	}
}

// TestPublishDataRootAtomicallyFencesOldGeneration verifies that publishing a
// new data root immediately bumps dataRootGen/controlGen and marks
// pluginsReloading=true before reloadPlugins runs, closing any cross-root window.
func TestPublishDataRootAtomicallyFencesOldGeneration(t *testing.T) {
	t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(t.TempDir(), "location.json"))
	root1 := t.TempDir()
	root2 := t.TempDir()
	cfg1 := config.Default()
	cfg1.DataRoot = root1
	cfg2 := config.Default()
	cfg2.DataRoot = root2
	if err := cfg2.EnsureDirs(); err != nil {
		t.Fatal(err)
	}

	a := &App{cfg: cfg1}
	a.shell.controlGen = 1
	a.handleControlSessionStart("sess-root1")

	if err := a.publishDataRoot(cfg2, dataroot.Status{Dir: root2}); err != nil {
		t.Fatalf("publishDataRoot failed: %v", err)
	}

	if _, err := a.requireLifecycleService(); !errors.Is(err, ErrServiceUnavailable) {
		t.Fatalf("requireLifecycleService after publishDataRoot = %v, want ErrServiceUnavailable", err)
	} else {
		var uerr *ServiceUnavailableError
		if !errors.As(err, &uerr) || uerr.Reason != "reloading" {
			t.Fatalf("unavailable reason = %+v, want reloading", uerr)
		}
	}
	sessCtx := control.WithSession(context.Background(), "sess-root1")
	if _, err := a.handleControlRequest(sessCtx, control.HostPluginID, control.ChannelAutoInstall, json.RawMessage(`{"action":"status"}`)); !errors.Is(err, control.ErrHostNotReady) {
		t.Fatalf("control request immediately after publishDataRoot = %v, want ErrHostNotReady", err)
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
	var hookRan, selectionFree, configFree, locationFree bool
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
		t.Fatalf("locks held during ReopenDataRoot reloadPlugins: selectionFree=%v configFree=%v locationFree=%v", selectionFree, configFree, locationFree)
	}
}

// TestMigrateDataRootReleasesLocksBeforePluginShutdown verifies that
// migrateDataRoot runs shutdownPlugins() strictly outside selectionMu,
// configMu, and location.lock so plugin OnDispose hooks cannot deadlock.
func TestMigrateDataRootReleasesLocksBeforePluginShutdown(t *testing.T) {
	base := t.TempDir()
	t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(base, "location.json"))
	for _, key := range []string{"REIMS_GO_DATA_ROOT", "REIMS_CTL_CONFIG_DIR", "REIMS_CTL_DATA_DIR"} {
		t.Setenv(key, "")
	}
	source := folderTestDir(t, base, "old")
	target := folderTestDir(t, base, "new")
	cfg := &config.Config{DataRoot: source, Locale: i18n.ZhCN}
	if err := cfg.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	if err := config.Save("", cfg); err != nil {
		t.Fatal(err)
	}
	if err := config.SaveLocation(source); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "images", "test.img"), []byte("img"), 0o600); err != nil {
		t.Fatal(err)
	}

	a := newDisplayTestApp(t, &appSecondDriver{id: "test-driver"})
	a.cfg = cfg
	a.openDataRoot()

	mgr, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: source, HostVersion: "0.3.0"})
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
	var hookRan, selectionFree, configFree, locationFree, migratingFenced bool
	if err := mgr.Registry().Register(plugin.PluginDef{
		Manifest: plugin.Manifest{
			Schema:  1,
			ID:      "test.migrate.lockorder.probe",
			Version: "1.0.0",
			Name:    plugin.LocalizedText{EnUS: "Migrate Lock Order Probe"},
		},
		Source:  plugin.SourceBuiltin,
		Trust:   plugin.TrustOfficial,
		Desired: true,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			sc.OnDispose(func() {
				hookRan = true
				a.mu.Lock()
				migratingFenced = a.shell.migratingData
				a.mu.Unlock()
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
	a.mu.Unlock()

	if err := a.migrateDataRoot(target, func(context.Context, string, string) error { return nil }); err != nil {
		t.Fatalf("migrateDataRoot failed: %v", err)
	}
	if !hookRan {
		t.Fatal("expected plugin OnDispose hook to run during migrateDataRoot")
	}
	if !migratingFenced {
		t.Fatal("expected migratingData=true to fence new operations while shutting down plugins")
	}
	if !selectionFree || !configFree || !locationFree {
		t.Fatalf("locks held during migrateDataRoot shutdownPlugins: selectionFree=%v configFree=%v locationFree=%v", selectionFree, configFree, locationFree)
	}
}

type zeroMapTestDriver struct {
	vm driver.VMInfo
}

func (d *zeroMapTestDriver) ID() string { return driver.BuiltinReimsMacOSDriverID }
func (d *zeroMapTestDriver) DisplayName() plugin.LocalizedText {
	return plugin.LocalizedText{EnUS: "ZeroMap"}
}
func (d *zeroMapTestDriver) RuntimeKind() string                    { return "reims-vgpu" }
func (d *zeroMapTestDriver) RuntimeAPIRange() string                { return ">=1.0.0" }
func (d *zeroMapTestDriver) Capabilities() []string                 { return []string{driver.CapOpenCore} }
func (d *zeroMapTestDriver) CreateSchema() *plugin.SettingsSchema   { return nil }
func (d *zeroMapTestDriver) SettingsSchema() *plugin.SettingsSchema { return nil }
func (d *zeroMapTestDriver) List(context.Context) ([]driver.VMInfo, error) {
	return []driver.VMInfo{d.vm}, nil
}
func (d *zeroMapTestDriver) Show(context.Context, string) (driver.VMInfo, error) { return d.vm, nil }
func (d *zeroMapTestDriver) ValidateCreate(context.Context, driver.CreateRequest) []driver.ValidationIssue {
	return nil
}
func (d *zeroMapTestDriver) Create(context.Context, driver.CreateRequest, io.Writer, io.Writer) error {
	return nil
}
func (d *zeroMapTestDriver) ValidateSet(context.Context, driver.SetRequest) []driver.ValidationIssue {
	return nil
}
func (d *zeroMapTestDriver) Set(context.Context, driver.SetRequest, io.Writer, io.Writer) error {
	return nil
}
func (d *zeroMapTestDriver) Start(context.Context, driver.StartRequest) (driver.StartResult, error) {
	return driver.StartResult{}, nil
}
func (d *zeroMapTestDriver) Stop(context.Context, string, bool, io.Writer, io.Writer) error {
	return nil
}
func (d *zeroMapTestDriver) Delete(context.Context, string, bool, io.Writer, io.Writer) error {
	return nil
}
func (d *zeroMapTestDriver) InvokeAction(_ context.Context, _ string, action string, _ map[string]any) (any, error) {
	if action == "enter_recovery" {
		return map[string]any{"running": true, "scheduled": true}, nil
	}
	return nil, nil
}

// TestZeroValueAppVMInventoryLazyMapsDoNotPanic verifies that a bare &App{}
// with uninitialized transitions/pendingChanges maps handles StartVM, StopVM,
// and EnterRecovery without panicking on nil map assignment.
func TestZeroValueAppVMInventoryLazyMapsDoNotPanic(t *testing.T) {
	t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(t.TempDir(), "location.json"))
	root := t.TempDir()
	vmDir := t.TempDir()
	reg := plugin.NewRegistry(nil)
	drv := &zeroMapTestDriver{
		vm: driver.VMInfo{
			DriverID:  driver.BuiltinReimsMacOSDriverID,
			Name:      "zero-map-vm",
			Directory: vmDir,
			State:     "stopped",
		},
	}
	if err := reg.Register(plugin.PluginDef{
		Manifest: plugin.Manifest{
			Schema:  1,
			ID:      "test.zeromap.driver",
			Version: "1.0.0",
			Name:    plugin.LocalizedText{EnUS: "ZeroMap"},
		},
		Source:  plugin.SourceBuiltin,
		Trust:   plugin.TrustOfficial,
		Desired: true,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			sc.Registry().RegisterGuestDriver(sc, driver.BuiltinReimsMacOSDriverID, drv)
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	reg.Reconcile(context.Background())
	router := driver.NewRouter(reg, func() string { return root })
	svc := vmlifecycle.New(reg, router, nil)

	// Intentionally leave a.vm.transitions and a.vm.pendingChanges nil.
	a := &App{
		cfg:          &config.Config{DataRoot: root, Locale: i18n.EnUS},
		lifecycleSvc: svc,
	}
	if err := a.StartVM(driver.BuiltinReimsMacOSDriverID, "zero-map-vm"); err != nil {
		t.Fatalf("StartVM on zero-value App failed: %v", err)
	}
	if err := a.StopVM(driver.BuiltinReimsMacOSDriverID, "zero-map-vm", true); err != nil {
		t.Fatalf("StopVM on zero-value App failed: %v", err)
	}
	if err := a.EnterRecovery("zero-map-vm"); err != nil {
		t.Fatalf("EnterRecovery on zero-value App failed: %v", err)
	}
	key := driver.NewVMRef(driver.BuiltinReimsMacOSDriverID, "zero-map-vm").Key()
	a.mu.Lock()
	gotPending := len(a.vm.pendingChanges[key])
	a.mu.Unlock()
	if gotPending != 1 {
		t.Fatalf("pendingChanges[%q] len = %d, want 1", key, gotPending)
	}
}
