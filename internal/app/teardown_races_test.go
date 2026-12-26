package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/control"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
	vmlifecycle "github.com/Nwflower/reims-go/internal/lifecycle"
	"github.com/Nwflower/reims-go/internal/macos/applevz"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/plugin"
)

// TestShutdownUnblocksInFlightReconcileWithoutDeadlockingOnReconcileMu proves
// that when plugin Reconcile(initCtx) holds registry.reconcileMu, shutdown()
// cancels initCtx and calls StopSupervisors() without blocking on reconcileMu.
func TestShutdownUnblocksInFlightReconcileWithoutDeadlockingOnReconcileMu(t *testing.T) {
	root := t.TempDir()
	mgr, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: root, HostVersion: "0.3.0"})
	if err != nil {
		t.Fatal(err)
	}
	activateEntered := make(chan struct{})
	if err := mgr.Registry().Register(plugin.PluginDef{
		Manifest: plugin.Manifest{
			Schema:  1,
			ID:      "test.blocking.reconcile",
			Version: "1.0.0",
			Name:    plugin.LocalizedText{EnUS: "Blocking Reconcile"},
		},
		Source:  plugin.SourceBuiltin,
		Trust:   plugin.TrustOfficial,
		Desired: true,
		Activate: func(ctx context.Context, sc *plugin.Scope) error {
			close(activateEntered)
			<-ctx.Done()
			return ctx.Err()
		},
	}); err != nil {
		t.Fatal(err)
	}

	a := &App{cfg: &config.Config{DataRoot: root}}
	initCtx, initCancel := context.WithCancel(context.Background())
	reconcileExited := make(chan struct{})
	go func() {
		defer close(reconcileExited)
		a.shell.pluginLifecycleMu.Lock()
		defer a.shell.pluginLifecycleMu.Unlock()
		a.mu.Lock()
		a.shell.initializing = &pluginGeneration{pluginMgr: mgr, lifetime: initCtx, cancelPlugins: initCancel}
		a.mu.Unlock()
		mgr.Registry().Reconcile(initCtx)
		mgr.Close()
	}()

	select {
	case <-activateEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("Reconcile did not enter plugin Activate")
	}

	shutdownDone := make(chan struct{})
	go func() {
		a.shutdown(context.Background())
		close(shutdownDone)
	}()

	select {
	case <-shutdownDone:
	case <-time.After(3 * time.Second):
		initCancel()
		t.Fatal("shutdown deadlocked on registry.reconcileMu during active Reconcile")
	}
	<-reconcileExited
}

// TestRestoreComputerUseOwnedVMsHonorsContextCancel verifies that orphaned
// temporary VM cleanup respects cancellation of ctx instead of bypassing it via
// context.WithoutCancel.
func TestRestoreComputerUseOwnedVMsHonorsContextCancel(t *testing.T) {
	root := t.TempDir()
	vmDir := t.TempDir()
	ref := driver.NewVMRef(driver.BuiltinReimsMacOSDriverID, "temp-owned")
	if err := writeComputerUseOwnership(vmDir, "test.plugin", ref.Key(), "base"); err != nil {
		t.Fatal(err)
	}
	reg := plugin.NewRegistry(nil)
	drv := &zeroMapTestDriver{
		vm: driver.VMInfo{
			DriverID:  driver.BuiltinReimsMacOSDriverID,
			Name:      "temp-owned",
			Directory: vmDir,
			State:     "running",
		},
	}
	if err := reg.Register(plugin.PluginDef{
		Manifest: plugin.Manifest{Schema: 1, ID: "test.owned.drv", Version: "1.0.0", Name: plugin.LocalizedText{EnUS: "Owned"}},
		Source:   plugin.SourceBuiltin,
		Trust:    plugin.TrustOfficial,
		Desired:  true,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			sc.Registry().RegisterGuestDriver(sc, driver.BuiltinReimsMacOSDriverID, drv)
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	reg.Reconcile(context.Background())
	a := &App{
		cfg:          &config.Config{DataRoot: root, Locale: i18n.EnUS},
		lifecycleSvc: vmlifecycle.New(reg, driver.NewRouter(reg, func() string { return root }), nil),
	}
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := a.restoreComputerUseOwnedVMs(canceledCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("restoreComputerUseOwnedVMs(canceled) = %v, want context.Canceled", err)
	}
}

// TestReloadDeferDoesNotClearNewerDataRootFence verifies that if a newer data
// root is published while an earlier reloadPlugins() is unwinding, the earlier
// reload's defer does NOT clear pluginsReloading=true owned by the newer root.
func TestReloadDeferDoesNotClearNewerDataRootFence(t *testing.T) {
	root1 := t.TempDir()
	root2 := t.TempDir()
	mgr, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: root1, HostVersion: "0.3.0"})
	if err != nil {
		t.Fatal(err)
	}
	a := &App{
		cfg:              &config.Config{DataRoot: root1},
		pluginGeneration: pluginGeneration{pluginMgr: mgr},
	}
	a.shell.dataRootGen = 1
	if err := mgr.Registry().Register(plugin.PluginDef{
		Manifest: plugin.Manifest{Schema: 1, ID: "test.fence.probe", Version: "1.0.0", Name: plugin.LocalizedText{EnUS: "Fence"}},
		Source:   plugin.SourceBuiltin,
		Trust:    plugin.TrustOfficial,
		Desired:  true,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			sc.OnDispose(func() {
				// Simulate a newer data-root publication advancing dataRootGen
				// and setting pluginsReloading=true while round 1 is unwinding.
				a.mu.Lock()
				a.cfg = &config.Config{DataRoot: root2}
				a.shell.dataRootGen++
				a.beginPluginReloadLocked()
				a.mu.Unlock()
			})
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	mgr.Registry().Reconcile(context.Background())

	a.reloadPlugins()

	a.mu.Lock()
	stillReloading := a.shell.reloadDone != nil
	a.mu.Unlock()
	if !stillReloading {
		t.Fatal("earlier reloadPlugins defer cleared pluginsReloading owned by a newer dataRootGen")
	}
}

// TestControlAutoInstallResumeRejectsCrossGenerationApproval proves that if a
// data root reload occurs while waiting for confirmation in
// resumeAutoInstallFromControl, the approval is rejected with ErrHostNotReady
// instead of granting permissions or calling autoinstall/resume on the new gen.
func TestControlAutoInstallResumeRejectsCrossGenerationApproval(t *testing.T) {
	root := t.TempDir()
	vmDir := t.TempDir()
	mgr, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: root, HostVersion: "0.3.0"})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()

	ep := &stubFailingAutoInstallEndpoint{status: "paused_for_user"}
	if err := mgr.Registry().Register(plugin.PluginDef{
		Manifest: plugin.Manifest{
			Schema:      1,
			ID:          "community.test.autoinstall",
			Version:     "1.0.0",
			Name:        plugin.LocalizedText{EnUS: "AutoInstall"},
			Permissions: []string{"vm:read", "vm:screen", "qmp:write", "vm:control"},
			Contributes: plugin.Contributes{
				AutoInstallers: []plugin.AutoInstallerContribution{{
					ID:            "test-macos",
					Title:         plugin.LocalizedText{EnUS: "AutoInstall"},
					GuestFamilies: []string{"macos"},
				}},
			},
		},
		Source:  plugin.SourceBuiltin,
		Trust:   plugin.TrustOfficial,
		Desired: true,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			sc.Registry().RegisterInProcessEndpoint(sc, ep)
			sc.Registry().RegisterGuestDriver(sc, driver.BuiltinReimsMacOSDriverID, &zeroMapTestDriver{
				vm: driver.VMInfo{DriverID: driver.BuiltinReimsMacOSDriverID, Name: "tahoe", Directory: vmDir, State: "running", Phase: driver.PhaseInstaller},
			})
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	mgr.Registry().Reconcile(context.Background())

	router := driver.NewRouter(mgr.Registry(), func() string { return root })
	a := &App{
		cfg:              &config.Config{DataRoot: root, Locale: i18n.EnUS},
		pluginGeneration: pluginGeneration{pluginMgr: mgr},
		driverRouter:     router,
		lifecycleSvc:     vmlifecycle.New(mgr.Registry(), router, nil),
	}
	a.controlGen = 1
	a.shell.dataRootGen = 1

	a.confirm.emit = func(p ConfirmPrompt) {
		go func() {
			// Simulate a data-root/plugin reload happening BEFORE the user clicks approve.
			a.mu.Lock()
			a.shell.dataRootGen++
			a.bumpControlGenLocked()
			a.mu.Unlock()
			_ = a.ResolveConfirmRequest(p.ID, true, 0, false)
		}()
	}

	ctx := control.WithSessionGen(control.WithSession(context.Background(), "sess-ai"), 1)
	_, err = a.resumeAutoInstallFromControl(ctx, "community.test.autoinstall", driver.BuiltinReimsMacOSDriverID, "tahoe")
	if !errors.Is(err, control.ErrHostNotReady) {
		t.Fatalf("resumeAutoInstallFromControl after cross-gen reload err = %v, want ErrHostNotReady", err)
	}
	vmKeyStr := driver.NewVMRef(driver.BuiltinReimsMacOSDriverID, "tahoe").Key()
	if a.hasEphemeralVMAccess("community.test.autoinstall", vmKeyStr) {
		t.Fatal("ephemeral VM access must not be granted after cross-generation reload")
	}
}

// TestMigrateDataRootPhase3RechecksLiveSourceState proves that if a VM becomes
// non-stopped between Phase 1 preflight and Phase 3 relocation, Phase 3 aborts
// with E_DATAROOT_BUSY_VMS before Relocate moves any files.
func TestMigrateDataRootPhase3RechecksLiveSourceState(t *testing.T) {
	base := t.TempDir()
	t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(base, "location.json"))
	for _, key := range []string{"REIMS_GO_DATA_ROOT", "REIMS_CTL_CONFIG_DIR", "REIMS_CTL_DATA_DIR"} {
		t.Setenv(key, "")
	}
	source := folderTestDir(t, base, "old")
	target := folderTestDir(t, base, "new")
	cfg := &config.Config{DataRoot: source, Locale: i18n.EnUS}
	if err := cfg.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	if err := config.Save("", cfg); err != nil {
		t.Fatal(err)
	}
	if err := config.SaveLocation(source); err != nil {
		t.Fatal(err)
	}
	vmDir := filepath.Join(source, "vms", "tahoe")
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		t.Fatal(err)
	}

	drv := &appSecondDriver{id: "test-driver", vms: []driver.VMInfo{{Name: "tahoe", Directory: vmDir, State: "stopped"}}}
	a := newDisplayTestApp(t, drv)
	a.cfg = cfg
	a.openDataRoot()

	// Install a plugin whose OnDispose simulates an external CLI suspending
	// the VM in the Phase 1 -> Phase 3 window by writing valid suspend files.
	mgr, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: source, HostVersion: "0.3.0"})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.Registry().Register(plugin.PluginDef{
		Manifest: plugin.Manifest{Schema: 1, ID: "test.migrate.race", Version: "1.0.0", Name: plugin.LocalizedText{EnUS: "Race"}},
		Source:   plugin.SourceBuiltin,
		Trust:    plugin.TrustOfficial,
		Desired:  true,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			sc.OnDispose(func() {
				_ = os.WriteFile(reims.SuspendStatePath(vmDir), []byte("state"), 0o600)
				_ = os.WriteFile(reims.SuspendMetaPath(vmDir), []byte(`{}`), 0o600)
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

	err = a.migrateDataRoot(target, func(context.Context, string, string) error {
		t.Fatal("syncPolicy/Relocate must not execute when source VM is no longer stopped in Phase 3")
		return nil
	})
	var coded *i18n.CodedError
	if !errors.As(err, &coded) || coded.Code != "E_DATAROOT_BUSY_VMS" {
		t.Fatalf("migrateDataRoot err = %v, want E_DATAROOT_BUSY_VMS", err)
	}
}

// TestMigrateDataRootPhase3RechecksAppleVZLiveState proves that if an Apple VZ
// instance appears in source/apple-vz in a non-stopped state between Phase 1
// and Phase 3 (after plugins were shut down), Phase 3 aborts before Relocate.
func TestMigrateDataRootPhase3RechecksAppleVZLiveState(t *testing.T) {
	base := t.TempDir()
	t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(base, "location.json"))
	for _, key := range []string{"REIMS_GO_DATA_ROOT", "REIMS_CTL_CONFIG_DIR", "REIMS_CTL_DATA_DIR"} {
		t.Setenv(key, "")
	}
	source := folderTestDir(t, base, "old")
	target := folderTestDir(t, base, "new")
	cfg := &config.Config{DataRoot: source, Locale: i18n.EnUS}
	if err := cfg.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	if err := config.Save("", cfg); err != nil {
		t.Fatal(err)
	}
	if err := config.SaveLocation(source); err != nil {
		t.Fatal(err)
	}

	drv := &appSecondDriver{id: "test-driver"}
	a := newDisplayTestApp(t, drv)
	a.cfg = cfg
	a.openDataRoot()

	mgr, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: source, HostVersion: "0.3.0"})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.Registry().Register(plugin.PluginDef{
		Manifest: plugin.Manifest{Schema: 1, ID: "test.migrate.applevz", Version: "1.0.0", Name: plugin.LocalizedText{EnUS: "AppleVZ Race"}},
		Source:   plugin.SourceBuiltin,
		Trust:    plugin.TrustOfficial,
		Desired:  true,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			sc.OnDispose(func() {
				// Simulate a native apple-vz VM created/started between Phase 1 and Phase 3.
				avzDir := filepath.Join(source, applevz.VMRoot, "arm-guest")
				_ = os.MkdirAll(avzDir, 0o755)
				_ = os.WriteFile(filepath.Join(avzDir, driver.OwnerMarkerFile), []byte(applevz.ID+"\n"), 0o600)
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

	err = a.migrateDataRoot(target, func(context.Context, string, string) error {
		t.Fatal("Relocate must not run when apple-vz inventory reports a non-stopped VM in Phase 3")
		return nil
	})
	var coded *i18n.CodedError
	if !errors.As(err, &coded) || coded.Code != "E_DATAROOT_BUSY_VMS" {
		t.Fatalf("migrateDataRoot err = %v, want E_DATAROOT_BUSY_VMS", err)
	}
}

// TestGuardedAutoInstallGrantsRejectStaleGenerationAtomically proves that once
// dataRootGen/controlGen advances, every guarded grant/session mutation rejects
// the stale guard atomically under its own lock without mutating shared maps.
func TestGuardedAutoInstallGrantsRejectStaleGenerationAtomically(t *testing.T) {
	root := t.TempDir()
	mgr1, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: root, HostVersion: "0.3.0"})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr1.Close()

	a := &App{
		cfg:              &config.Config{DataRoot: root, Locale: i18n.EnUS},
		pluginGeneration: pluginGeneration{pluginMgr: mgr1},
	}
	a.controlGen = 1
	a.shell.dataRootGen = 1

	vm := driver.VMInfo{DriverID: driver.BuiltinReimsMacOSDriverID, Name: "tahoe", Directory: t.TempDir()}
	vmKeyStr := vm.Ref().Key()
	guard := &controlResumeGuard{
		mgr:          mgr1,
		controlGen:   1,
		dataRootGen:  1,
		session:      "sess-g1",
		sessionGen:   1,
		sessionGenOK: true,
		vmRef:        vm.Ref(),
		vmDir:        vm.Directory,
	}

	// Simulate generation advancing right before each guarded write commits.
	a.mu.Lock()
	a.shell.dataRootGen = 2
	a.controlGen = 2
	a.mu.Unlock()

	if _, err := a.grantEphemeralVMAccessGuarded("test.auto", vmKeyStr, guard); !errors.Is(err, control.ErrHostNotReady) {
		t.Fatalf("grantEphemeralVMAccessGuarded err = %v, want ErrHostNotReady", err)
	}
	if a.hasEphemeralVMAccess("test.auto", vmKeyStr) {
		t.Fatal("stale guard mutated ephemeralVMAccess")
	}
	if _, err := a.grantProtectedPhaseGuarded(mgr1, "test.auto", vmKeyStr, driver.PhaseInstaller, 0, true, guard); !errors.Is(err, control.ErrHostNotReady) {
		t.Fatalf("grantProtectedPhaseGuarded err = %v, want ErrHostNotReady", err)
	}
	if _, ok := a.lookupProtectedPhaseGrant("test.auto", vmKeyStr); ok {
		t.Fatal("stale guard mutated protectedPhaseGrants")
	}
	if err := a.resumeAgentSessionGuarded(mgr1, vm.DriverID, vm.Name, guard); !errors.Is(err, control.ErrHostNotReady) {
		t.Fatalf("resumeAgentSessionGuarded err = %v, want ErrHostNotReady", err)
	}
	if _, _, _, err := a.beginAgentSessionGuarded(mgr1, "test.auto", vm, sessionOptions{autoInstall: true, armWatch: true, label: "Auto", stage: "stage1", secretKey: "secret_key", saveUnlock: true}, guard); !errors.Is(err, control.ErrHostNotReady) {
		t.Fatalf("beginAgentSessionGuarded err = %v, want ErrHostNotReady", err)
	}
	if a.hasActiveAgentSession(vmKeyStr) {
		t.Fatal("stale guard created an active agent session")
	}
}

// TestGuardedRollbackPreservesNewGenerationSameKeyGrants proves that:
//  1. A stale gen-1 rollback (after gen-2 writes same-key ephemeral and
//     protected-phase grants) cannot delete gen-2's grants — neither via guard
//     check nor via exact token matching.
//  2. A stale gen-1 post-RPC beginAgentSessionGuarded cannot
//     overwrite gen-2's active session config or attach a watcher to it.
func TestGuardedRollbackPreservesNewGenerationSameKeyGrants(t *testing.T) {
	root1 := t.TempDir()
	root2 := t.TempDir()
	mgr1, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: root1, HostVersion: "0.3.0"})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr1.Close()
	mgr2, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: root2, HostVersion: "0.3.0"})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr2.Close()

	a := &App{
		cfg:              &config.Config{DataRoot: root1, Locale: i18n.EnUS},
		pluginGeneration: pluginGeneration{pluginMgr: mgr1},
	}
	a.controlGen = 1
	a.shell.dataRootGen = 1

	vm := driver.VMInfo{DriverID: driver.BuiltinReimsMacOSDriverID, Name: "tahoe", Directory: t.TempDir()}
	vmKeyStr := vm.Ref().Key()
	guard1 := &controlResumeGuard{
		mgr:          mgr1,
		controlGen:   1,
		dataRootGen:  1,
		session:      "sess-g1",
		sessionGen:   1,
		sessionGenOK: true,
		vmRef:        vm.Ref(),
		vmDir:        vm.Directory,
	}

	// Gen 1 writes its ephemeral and protected-phase grants before RPC starts.
	ephTok1, err := a.grantEphemeralVMAccessGuarded("test.auto", vmKeyStr, guard1)
	if err != nil || ephTok1 == 0 {
		t.Fatalf("gen1 grantEphemeralVMAccessGuarded = (%d, %v)", ephTok1, err)
	}
	phaseTok1, err := a.grantProtectedPhaseGuarded(mgr1, "test.auto", vmKeyStr, driver.PhaseInstaller, 0, true, guard1)
	if err != nil || phaseTok1 == 0 {
		t.Fatalf("gen1 grantProtectedPhaseGuarded = (%d, %v)", phaseTok1, err)
	}

	// Host reloads into Gen 2 and Gen 2 establishes its own same-key grants & session.
	a.mu.Lock()
	a.cfg = &config.Config{DataRoot: root2, Locale: i18n.EnUS}
	a.pluginMgr = mgr2
	a.shell.dataRootGen = 2
	a.controlGen = 2
	a.mu.Unlock()

	guard2 := &controlResumeGuard{
		mgr:          mgr2,
		controlGen:   2,
		dataRootGen:  2,
		session:      "sess-g2",
		sessionGen:   2,
		sessionGenOK: true,
		vmRef:        vm.Ref(),
		vmDir:        vm.Directory,
	}
	ephTok2, err := a.grantEphemeralVMAccessGuarded("test.auto", vmKeyStr, guard2)
	if err != nil || ephTok2 == ephTok1 {
		t.Fatalf("gen2 grantEphemeralVMAccessGuarded = (%d, %v), want distinct token", ephTok2, err)
	}
	phaseTok2, err := a.grantProtectedPhaseGuarded(mgr2, "test.auto", vmKeyStr, driver.PhaseRecovery, 0, true, guard2)
	if err != nil || phaseTok2 == phaseTok1 {
		t.Fatalf("gen2 grantProtectedPhaseGuarded = (%d, %v), want distinct token", phaseTok2, err)
	}
	wctx2, wgen2, ok, err := a.beginAgentSessionGuarded(mgr2, "test.auto", vm, sessionOptions{autoInstall: true, armWatch: true, label: "Gen2", stage: "stage2", secretKey: "gen2_secret", saveUnlock: true}, guard2)
	if err != nil || !ok || wctx2 == nil || wgen2 == 0 {
		t.Fatalf("gen2 beginAgentSessionGuarded = (%v, %d, %v, %v)", wctx2, wgen2, ok, err)
	}

	// Stale Gen 1 RPC failure rollback must NOT touch Gen 2's same-key grants
	// (tested both with guard1 and even with nil guard using stale tokens).
	a.revokeEphemeralVMAccessGuarded("test.auto", vmKeyStr, ephTok1, guard1)
	a.revokeProtectedPhase(phaseRevocation{mgr: mgr1, pluginID: "test.auto", vmKey: vmKeyStr, token: phaseTok1, guard: guard1}, "resume_failed")
	a.revokeEphemeralVMAccessGuarded("test.auto", vmKeyStr, ephTok1, nil)
	a.revokeProtectedPhase(phaseRevocation{mgr: mgr1, pluginID: "test.auto", vmKey: vmKeyStr, token: phaseTok1, guard: nil}, "resume_failed")

	if !a.hasEphemeralVMAccess("test.auto", vmKeyStr) {
		t.Fatal("stale gen-1 rollback deleted gen-2 ephemeralVMAccess grant")
	}
	g, ok := a.lookupProtectedPhaseGrant("test.auto", vmKeyStr)
	if !ok || g.phase != driver.PhaseRecovery || g.token != phaseTok2 {
		t.Fatalf("gen-2 protectedPhaseGrant corrupted: (%+v, %v)", g, ok)
	}

	// Stale Gen 1 post-RPC session/config/watcher setup must reject atomically
	// without overwriting Gen 2's session config or cancelling Gen 2's watcher.
	if _, _, _, err := a.beginAgentSessionGuarded(mgr1, "test.auto", vm, sessionOptions{autoInstall: true, armWatch: true, label: "Gen1", stage: "stage1", secretKey: "gen1_secret", saveUnlock: false}, guard1); !errors.Is(err, control.ErrHostNotReady) {
		t.Fatalf("stale gen-1 beginAgentSessionGuarded err = %v, want ErrHostNotReady", err)
	}
	a.sessions.mu.Lock()
	sess := a.sessions.active[vmKeyStr]
	secret := sess.secretSetting
	saveUnlock := sess.saveUnlockCredential
	curWatchGen := sess.watchGen
	a.sessions.mu.Unlock()
	if secret != "gen2_secret" || !saveUnlock || curWatchGen != wgen2 {
		t.Fatalf("gen-2 session mutated by stale gen-1 commit: secret=%q saveUnlock=%v watchGen=%d (want gen2_secret, true, %d)", secret, saveUnlock, curWatchGen, wgen2)
	}
	select {
	case <-wctx2.Done():
		t.Fatal("gen-2 watcher context was canceled by stale gen-1 commit")
	default:
	}
}

func TestStartGuestToolsServerRejectedAfterShutdown(t *testing.T) {
	a := &App{cfg: &config.Config{DataRoot: t.TempDir()}}
	a.shutdown(context.Background())

	srv, port, created, err := a.startGuestToolsServer()
	if err == nil || srv != nil || port != 0 || created {
		t.Fatalf("startGuestToolsServer after shutdown = (%v, %d, %v, %v), want error and nil server", srv, port, created, err)
	}
	a.mu.Lock()
	published := a.guestTools
	a.mu.Unlock()
	if published != nil {
		t.Fatal("guestTools server was published after shutdown")
	}
}
