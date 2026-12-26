package app

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	vmlifecycle "github.com/Nwflower/reims-go/internal/lifecycle"
	"github.com/Nwflower/reims-go/internal/plugin"
)

func newR3TestManager(t *testing.T, dataRoot string) *plugin.Manager {
	t.Helper()
	mgr, err := plugin.NewManager(plugin.ManagerOptions{
		DataRoot:    dataRoot,
		HostVersion: "0.3.0",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mgr.Close() })
	return mgr
}

func TestSessionUpdateCannotClearHostTakeoverOrUserPause(t *testing.T) {
	dataRoot := t.TempDir()
	mgr := newR3TestManager(t, dataRoot)
	pauseManual := 0
	vm := driver.VMInfo{
		DriverID: driver.BuiltinReimsMacOSDriverID,
		Name:     "tahoe-takeover",
		State:    "running",
		Phase:    driver.PhaseNormal,
	}
	drvReg := plugin.NewRegistry(nil)
	stubDrv := &stubMultiVMMacOSDriver{vms: []driver.VMInfo{vm}}
	if err := drvReg.Register(plugin.PluginDef{
		Manifest: plugin.Manifest{
			Schema:  1,
			ID:      "test.macos.driver.r3",
			Version: "1.0.0",
			Name:    plugin.LocalizedText{EnUS: "macOS Stub"},
		},
		Source:  plugin.SourceBuiltin,
		Trust:   plugin.TrustOfficial,
		Desired: true,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			sc.Registry().RegisterGuestDriver(sc, driver.BuiltinReimsMacOSDriverID, stubDrv)
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	drvReg.Reconcile(context.Background())
	router := driver.NewRouter(drvReg, func() string { return dataRoot })
	stateTable := driver.NewStateTable()
	router.SetStateTable(stateTable)

	a := &App{
		cfg: &config.Config{
			DataRoot:              dataRoot,
			AgentTakeoverPauseSec: &pauseManual,
		},
		pluginGeneration: pluginGeneration{pluginMgr: mgr},
		driverRouter:     router,
		vmStateTable:     stateTable,
		lifecycleSvc:     vmlifecycle.New(drvReg, router, nil),
	}
	const pluginID = "builtin.macos.autoinstall"
	key := vm.Ref().Key()
	a.grantEphemeralVMAccess(pluginID, key)
	a.vm.lastVMs = []driver.VMListItem{{DriverID: vm.DriverID, Name: vm.Name, State: "running"}}
	a.vm.lastVMsAt = time.Now()
	a.beginAgentSession(mgr, pluginID, vm, "AutoInstall", "stage2", "auto", true)

	// 1. Physical user takeover (manual policy / pauseSec=0) must not be cleared
	//    by the plugin sending host/session.update with paused_for_user=false.
	a.handlePhysicalUserTakeover(key, "keyboard")
	if err := a.checkUserTakeover(key, vm.Name); err == nil {
		t.Fatal("expected checkUserTakeover to block after physical takeover")
	}
	rawFalse, _ := json.Marshal(map[string]any{
		"vm":              key,
		"status":          "running",
		"paused_for_user": false,
	})
	if _, err := a.handleSessionUpdate(context.Background(), rawFalse, mgr, pluginID); err != nil {
		t.Fatalf("handleSessionUpdate: %v", err)
	}
	if err := a.checkUserTakeover(key, vm.Name); err == nil {
		t.Fatal("plugin session.update(paused_for_user=false) bypassed host physical takeover pause")
	}

	// Host ResumeAgentSession is the sole resume entry point.
	if err := a.ResumeAgentSession(vm.DriverID, vm.Name); err != nil {
		t.Fatalf("ResumeAgentSession: %v", err)
	}
	if err := a.checkUserTakeover(key, vm.Name); err != nil {
		t.Fatalf("expected resumed session to pass checkUserTakeover, got %v", err)
	}

	// 2. Explicit user PauseAgentSession must also resist plugin paused_for_user=false.
	if err := a.PauseAgentSession(vm.DriverID, vm.Name); err != nil {
		t.Fatalf("PauseAgentSession: %v", err)
	}
	if _, err := a.handleSessionUpdate(context.Background(), rawFalse, mgr, pluginID); err != nil {
		t.Fatalf("handleSessionUpdate after PauseAgentSession: %v", err)
	}
	if err := a.checkUserTakeover(key, vm.Name); err == nil {
		t.Fatal("plugin session.update(paused_for_user=false) bypassed explicit user PauseAgentSession")
	}
	_ = a.ResumeAgentSession(vm.DriverID, vm.Name)

	// 3. Plugin-initiated pause (not hostPaused / takeoverPaused) CAN still be cleared by plugin.
	rawTrue, _ := json.Marshal(map[string]any{
		"vm":              key,
		"status":          "paused_for_user",
		"paused_for_user": true,
	})
	if _, err := a.handleSessionUpdate(context.Background(), rawTrue, mgr, pluginID); err != nil {
		t.Fatalf("handleSessionUpdate(true): %v", err)
	}
	if err := a.checkUserTakeover(key, vm.Name); err == nil {
		t.Fatal("expected plugin-initiated paused_for_user=true to pause input")
	}
	if _, err := a.handleSessionUpdate(context.Background(), rawFalse, mgr, pluginID); err != nil {
		t.Fatalf("handleSessionUpdate(false) after plugin pause: %v", err)
	}
	if err := a.checkUserTakeover(key, vm.Name); err != nil {
		t.Fatalf("plugin should be able to clear its own non-host pause, got %v", err)
	}
}

func TestStartAutoInstallSessionWatchCancelsPriorGeneration(t *testing.T) {
	dataRoot := t.TempDir()
	mgr := newR3TestManager(t, dataRoot)
	a := &App{
		cfg:              &config.Config{DataRoot: dataRoot},
		pluginGeneration: pluginGeneration{pluginMgr: mgr},
	}
	const pluginID = "builtin.macos.autoinstall"
	vm := driver.VMInfo{DriverID: driver.BuiltinReimsMacOSDriverID, Name: "tahoe-gen", State: "running"}
	key := vm.Ref().Key()
	a.beginAgentSession(mgr, pluginID, vm, "AutoInstall", "stage1", "lock", true)

	ctx1, gen1, ok := a.startAutoInstallSessionWatch(key, pluginID)
	if !ok || gen1 == 0 {
		t.Fatalf("first startAutoInstallSessionWatch failed: ok=%v gen=%d", ok, gen1)
	}
	if !a.isCurrentAutoInstallSessionWatch(key, pluginID, gen1) {
		t.Fatal("gen1 should be current before replacement")
	}

	// Re-starting auto-install on the same VM reuses the session but MUST cancel
	// watcher 1 and advance the generation so watcher 1 cannot end or wipe run 2.
	a.beginAgentSession(mgr, pluginID, vm, "AutoInstall", "stage1", "lock", true)
	ctx2, gen2, ok := a.startAutoInstallSessionWatch(key, pluginID)
	if !ok || gen2 <= gen1 {
		t.Fatalf("second startAutoInstallSessionWatch failed: ok=%v gen1=%d gen2=%d", ok, gen1, gen2)
	}
	select {
	case <-ctx1.Done():
	default:
		t.Fatal("prior watcher context was not canceled when superseded")
	}
	if a.isCurrentAutoInstallSessionWatch(key, pluginID, gen1) {
		t.Fatal("superseded gen1 must no longer be reported as current")
	}
	if !a.isCurrentAutoInstallSessionWatch(key, pluginID, gen2) {
		t.Fatal("new gen2 must be current")
	}
	select {
	case <-ctx2.Done():
		t.Fatal("new watcher context must remain active")
	default:
	}
}

func TestHasUnboundAgentSessionExpiresRunningGraceWindow(t *testing.T) {
	dataRoot := t.TempDir()
	mgr := newR3TestManager(t, dataRoot)
	a := &App{
		cfg:              &config.Config{DataRoot: dataRoot},
		pluginGeneration: pluginGeneration{pluginMgr: mgr},
	}
	vm := driver.VMInfo{DriverID: driver.BuiltinReimsMacOSDriverID, Name: "tahoe-unbound", State: "running"}
	key := vm.Ref().Key()
	a.vm.lastVMs = []driver.VMListItem{{DriverID: vm.DriverID, Name: vm.Name, State: "running"}}
	a.beginAgentSession(mgr, "builtin.macos.autoinstall", vm, "AutoInstall", "stage1", "lock", true)

	if !a.hasUnboundAgentSession() {
		t.Fatal("freshly started running unbound session should request fast polling")
	}

	// Once unboundSince passes sessionDiscoverGraceWindow, fast 500ms polling stops.
	a.sessions.mu.Lock()
	a.sessions.active[key].unboundSince = time.Now().Add(-sessionDiscoverGraceWindow - time.Second)
	a.sessions.mu.Unlock()
	if a.hasUnboundAgentSession() {
		t.Fatal("running session with permanently missing PID must exit 500ms fast polling after grace window")
	}

	// Restarting / rebinding refreshes unboundSince so fast discovery resumes.
	a.sessions.mu.Lock()
	a.sessions.active[key].unboundSince = time.Now()
	a.sessions.mu.Unlock()
	if !a.hasUnboundAgentSession() {
		t.Fatal("refreshed unboundSince should re-enable fast discovery")
	}
}

func TestResolveConfirmRequestConcurrentWithCancelNeverPanics(t *testing.T) {
	for i := 0; i < 100; i++ {
		a := &App{
			confirm: confirmController{pending: map[string]chan ConfirmResolution{}},
		}
		ch := make(chan ConfirmResolution, 1)
		a.confirm.pending["confirm-1"] = ch

		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = a.ResolveConfirmRequest("confirm-1", true, 30, false)
		}()
		go func() {
			defer wg.Done()
			a.cancelPendingConfirmations()
		}()
		wg.Wait()
	}
}

func TestClearTelemetryColdRebootPreservePreventsStaleReuse(t *testing.T) {
	a := &App{}
	key := vmKey("cold-reboot-abort")
	a.recordTelemetryMilestone(key, "serial:xnu")
	a.recordTelemetryQemuError(key, "stale qemu warning")
	a.recordTelemetryColdReboot(key)
	// Simulate cold-reboot watcher aborting before StartVM.
	a.clearTelemetryColdRebootPreserve(key)
	// Subsequent normal manual boot must reset stale milestones and errors.
	a.resetTelemetryForBoot(key, t.TempDir())

	a.obs.telemetryMu.Lock()
	st := a.obs.vmTelemetry[key]
	milestones := len(st.milestones)
	qemuErrs := len(st.qemuErrors)
	a.obs.telemetryMu.Unlock()
	if milestones != 0 || qemuErrs != 0 {
		t.Fatalf("expected cleared preserve flag to reset telemetry on next boot, got milestones=%d errors=%d", milestones, qemuErrs)
	}
}
