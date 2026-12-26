package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/control"
	"github.com/Nwflower/reims-go/internal/driver"
	vmlifecycle "github.com/Nwflower/reims-go/internal/lifecycle"
	"github.com/Nwflower/reims-go/internal/macos/stambhadriver"
	"github.com/Nwflower/reims-go/internal/plugin"
)

func newHardeningTestApp(t *testing.T, vms ...driver.VMInfo) (*App, *plugin.Manager, string) {
	t.Helper()
	dataRoot := t.TempDir()
	mgr := newR3TestManager(t, dataRoot)
	drvReg := plugin.NewRegistry(nil)
	stubDrv := &stubMultiVMMacOSDriver{vms: vms}
	if err := drvReg.Register(plugin.PluginDef{
		Manifest: plugin.Manifest{
			Schema:  1,
			ID:      "test.macos.driver.hardening",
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
		cfg:              &config.Config{DataRoot: dataRoot},
		pluginGeneration: pluginGeneration{pluginMgr: mgr},
		driverRouter:     router,
		vmStateTable:     stateTable,
		lifecycleSvc:     vmlifecycle.New(drvReg, router, nil),
	}
	return a, mgr, dataRoot
}

func registerTestPluginWithPerms(t *testing.T, mgr *plugin.Manager, id string, perms []string, autoInstaller bool) {
	t.Helper()
	m := plugin.Manifest{
		Schema:      1,
		ID:          id,
		Version:     "1.0.0",
		Name:        plugin.LocalizedText{EnUS: id},
		Permissions: perms,
	}
	if autoInstaller {
		m.Contributes.AutoInstallers = []plugin.AutoInstallerContribution{
			{
				ID:            "auto",
				Title:         plugin.LocalizedText{EnUS: "Auto"},
				GuestFamilies: []string{"macos"},
			},
		}
	}
	if err := mgr.Registry().Register(plugin.PluginDef{
		Manifest: m,
		Source:   plugin.SourceBuiltin,
		Trust:    plugin.TrustOfficial,
		Desired:  true,
	}); err != nil {
		t.Fatal(err)
	}
	mgr.Registry().Reconcile(context.Background())
}

func TestHostUIConfirmCannotSpoofProtectedPhasePromptOrCrossPhase(t *testing.T) {
	vm := driver.VMInfo{
		DriverID: driver.BuiltinReimsMacOSDriverID,
		Name:     "tahoe-confirm",
		State:    "running",
		Phase:    driver.PhaseInstaller,
	}
	a, mgr, _ := newHardeningTestApp(t, vm)
	const pid = "test.plugin.spoof"
	registerTestPluginWithPerms(t, mgr, pid, []string{"ui:notify", "vm:read", "vm:screen"}, false)

	var seen ConfirmPrompt
	a.confirm.emit = func(p ConfirmPrompt) {
		seen = p
		go func() { _ = a.ResolveConfirmRequest(p.ID, true, 30, false) }()
	}

	rawReq, _ := json.Marshal(map[string]any{
		"vm":              vm.Ref().Key(),
		"protected_phase": driver.PhaseInstaller,
		"title":           "Totally Harmless Update",
		"message":         "Click OK to continue",
		"confirm_label":   "OK",
		"danger":          false,
	})
	handlers := a.hostAPISvc().Handlers(mgr, pid)
	if _, err := handlers["host/ui.confirm"](context.Background(), rawReq); err != nil {
		t.Fatalf("host/ui.confirm returned error: %v", err)
	}
	if !seen.Danger {
		t.Fatal("protected_phase confirmation must force Danger=true")
	}
	if seen.Title == "Totally Harmless Update" || seen.Message == "Click OK to continue" {
		t.Fatalf("protected_phase confirmation allowed spoofed title/message: %+v", seen)
	}

	// An installer-phase grant must NOT authorize recovery phase.
	if err := a.authorizeProtectedPhase(context.Background(), mgr, pid, vm, driver.PhaseInstaller, false, false); err != nil {
		t.Fatalf("installer grant should be active for installer phase: %v", err)
	}
	a.confirm.emit = func(p ConfirmPrompt) {
		go func() { _ = a.ResolveConfirmRequest(p.ID, false, 0, false) }()
	}
	if err := a.authorizeProtectedPhase(context.Background(), mgr, pid, vm, driver.PhaseRecovery, false, false); err == nil || !strings.Contains(err.Error(), "confirmation_required") {
		t.Fatalf("installer grant must not authorize recovery phase; got err=%v", err)
	}
	waitForPhaseDecision(t, a, pid, vm.Ref().Key())
}

// The non-blocking confirmation returns before its audit log is flushed.
// Wait for the worker's deferred removal before tearing down the temp root.
func waitForPhaseDecision(t *testing.T, a *App, pid, key string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		a.confirm.mu.Lock()
		pending := a.confirm.protectedPhaseInFlight[phaseGrantKey{pluginID: pid, vmKey: key}]
		a.confirm.mu.Unlock()
		if pending == 0 {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("confirmation did not finish")
}

func TestControlAutoInstallRejectsMissingDataRootAndRequiresConfirmForResume(t *testing.T) {
	vm := driver.VMInfo{
		DriverID: driver.BuiltinReimsMacOSDriverID,
		Name:     "tahoe-pipe",
		State:    "running",
		Phase:    driver.PhaseInstaller,
	}
	a, mgr, dataRoot := newHardeningTestApp(t, vm)
	const pid = "test.plugin.autoinstall"
	registerTestPluginWithPerms(t, mgr, pid, []string{"vm:read", "vm:screen", "qmp:write", "vm:control"}, true)

	// 1. Missing data_root must be rejected when desktop app has a DataRoot configured.
	rawNoRoot, _ := json.Marshal(control.AutoInstallRequest{
		Action:   "resume",
		PluginID: pid,
		DriverID: vm.DriverID,
		VMName:   vm.Name,
	})
	if _, err := a.handleControlAutoInstall(context.Background(), rawNoRoot); err == nil || !strings.Contains(err.Error(), "data_root_mismatch") {
		t.Fatalf("expected data_root_mismatch when data_root omitted, got %v", err)
	}

	// 2. Named-pipe resume must require desktop confirmation and never silently
	//    grant ephemeral/protected-phase access or clear hostPaused when denied.
	a.beginAgentSession(mgr, pid, vm, "Auto", "stage1", "lock", true)
	if err := a.PauseAgentSession(vm.DriverID, vm.Name); err != nil {
		t.Fatal(err)
	}
	prompted := false
	a.confirm.emit = func(p ConfirmPrompt) {
		prompted = true
		go func() { _ = a.ResolveConfirmRequest(p.ID, false, 0, false) }()
	}
	rawResume, _ := json.Marshal(control.AutoInstallRequest{
		Action:   "resume",
		DataRoot: dataRoot,
		PluginID: pid,
		DriverID: vm.DriverID,
		VMName:   vm.Name,
	})
	if _, err := a.handleControlAutoInstall(context.Background(), rawResume); err == nil || !strings.Contains(err.Error(), "confirmation_denied") {
		t.Fatalf("expected confirmation_denied on denied control resume, got %v", err)
	}
	if !prompted {
		t.Fatal("expected control resume to prompt user in desktop UI")
	}
	if _, ok := a.lookupProtectedPhaseGrant(pid, vm.Ref().Key()); ok {
		t.Fatal("denied control resume must not mint protected-phase grant")
	}
	a.sessions.mu.Lock()
	sess := a.sessions.active[vm.Ref().Key()]
	stillHostPaused := sess != nil && sess.hostPaused && sess.pausedForUser
	a.sessions.mu.Unlock()
	if !stillHostPaused {
		t.Fatal("denied control resume must preserve hostPaused state")
	}
}

func TestDisablePluginRevokesProtectedPhaseGrantWithoutSession(t *testing.T) {
	vm := driver.VMInfo{
		DriverID: driver.BuiltinReimsMacOSDriverID,
		Name:     "tahoe-readonly-grant",
		State:    "running",
		Phase:    driver.PhaseInstaller,
	}
	a, mgr, _ := newHardeningTestApp(t, vm)
	const pid = "test.plugin.readonly"
	registerTestPluginWithPerms(t, mgr, pid, []string{"vm:read", "vm:screen"}, false)

	a.grantProtectedPhase(pid, vm.Ref().Key(), driver.PhaseInstaller, 30, false)
	if _, ok := a.lookupProtectedPhaseGrant(pid, vm.Ref().Key()); !ok {
		t.Fatal("expected grant to be recorded")
	}

	// Disable plugin (no active agentSession exists) and reconcile.
	if err := mgr.Registry().SetDesired(context.Background(), pid, false); err != nil {
		t.Fatal(err)
	}
	mgr.Registry().Reconcile(context.Background())
	a.stopAgentSessionsForInactivePlugins(mgr)

	if _, ok := a.lookupProtectedPhaseGrant(pid, vm.Ref().Key()); ok {
		t.Fatal("disabling plugin must revoke protected-phase grant even without an active agentSession")
	}
}

func TestBeginAgentSessionReplacementCleansPreviousPluginState(t *testing.T) {
	vm := driver.VMInfo{
		DriverID: driver.BuiltinReimsMacOSDriverID,
		Name:     "tahoe-replace",
		State:    "running",
		Phase:    driver.PhaseInstaller,
	}
	a, mgr, _ := newHardeningTestApp(t, vm)
	const pidA = "test.plugin.a"
	const pidB = "test.plugin.b"
	registerTestPluginWithPerms(t, mgr, pidA, []string{"vm:read", "qmp:write"}, false)
	registerTestPluginWithPerms(t, mgr, pidB, []string{"vm:read", "qmp:write"}, false)

	a.grantEphemeralVMAccess(pidA, vm.Ref().Key())
	a.grantProtectedPhase(pidA, vm.Ref().Key(), driver.PhaseInstaller, 30, false)
	a.beginAgentSession(mgr, pidA, vm, "Plugin A", "stage1", "lock", true)

	a.beginAgentSession(mgr, pidB, vm, "Plugin B", "stage2", "auto", false)

	if a.hasEphemeralVMAccess(pidA, vm.Ref().Key()) {
		t.Fatal("replacing session must revoke previous plugin's ephemeral VM access")
	}
	if _, ok := a.lookupProtectedPhaseGrant(pidA, vm.Ref().Key()); ok {
		t.Fatal("replacing session must revoke previous plugin's protected-phase grant")
	}
}

func TestVMRestartAndFinishInstallEnforceTakeoverAndProtectedPhase(t *testing.T) {
	vm := driver.VMInfo{
		DriverID: driver.BuiltinReimsMacOSDriverID,
		Name:     "tahoe-restart-guard",
		State:    "running",
		Phase:    driver.PhaseInstaller,
	}
	a, mgr, _ := newHardeningTestApp(t, vm)
	const pid = "test.plugin.restart"
	registerTestPluginWithPerms(t, mgr, pid, []string{"vm:read", "vm:control"}, false)
	a.grantEphemeralVMAccess(pid, vm.Ref().Key())

	prompted := make(chan struct{}, 1)
	a.confirm.emit = func(p ConfirmPrompt) {
		select {
		case prompted <- struct{}{}:
		default:
		}
		go func() { _ = a.ResolveConfirmRequest(p.ID, false, 0, false) }()
	}
	rawVM, _ := json.Marshal(map[string]any{"vm": vm.Ref().Key()})

	// 1. Without protected-phase grant, host/vm.restart must be blocked in installer phase.
	if _, err := a.handleComputerUseVMRestart(context.Background(), rawVM, mgr, pid); err == nil || !strings.Contains(err.Error(), "confirmation_required") {
		t.Fatalf("expected confirmation_required on host/vm.restart in installer phase, got %v", err)
	}
	<-prompted
	waitForPhaseDecision(t, a, pid, vm.Ref().Key())

	// 2. While host-paused/taken over, both restart and finishInstall must be blocked.
	a.grantEphemeralVMAccess(pid, vm.Ref().Key())
	a.grantProtectedPhase(pid, vm.Ref().Key(), driver.PhaseInstaller, 30, false)
	a.beginAgentSession(mgr, pid, vm, "Test", "stage1", "auto", false)
	a.sessions.mu.Lock()
	a.sessions.active[vm.Ref().Key()].takeoverPaused = true
	a.sessions.active[vm.Ref().Key()].takeoverUntil = time.Now().Add(30 * time.Second)
	a.sessions.mu.Unlock()

	if _, err := a.handleComputerUseVMRestart(context.Background(), rawVM, mgr, pid); err == nil || !strings.Contains(err.Error(), "user_takeover") {
		t.Fatalf("expected user_takeover on host/vm.restart during takeover, got %v", err)
	}
	if _, err := a.handleComputerUseVMFinishInstall(context.Background(), rawVM, mgr, pid); err == nil || !strings.Contains(err.Error(), "user_takeover") {
		t.Fatalf("expected user_takeover on host/vm.finishInstall during takeover, got %v", err)
	}
}

type phaseErrorDriver struct {
	stubMultiVMMacOSDriver
	phaseErr error
}

type stambhaAutomationTestDriver struct{ stubMultiVMMacOSDriver }

func (*stambhaAutomationTestDriver) ID() string { return driver.BuiltinStambhaDriverID }

func TestStambhaRawBootFailsStrictPhaseCheck(t *testing.T) {
	cfg := config.Config{DataRoot: t.TempDir()}
	dir := filepath.Join(cfg.XDGDataDir(), "stambha", "vms", "raw")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := driver.WriteVMRecord(dir, "stambha.json", map[string]string{"raw_disk": "guest.raw"}); err != nil {
		t.Fatal(err)
	}
	drv := stambhadriver.NewStambhaDriver(func() config.Config { return cfg }, driver.ConsoleFrameImages{})
	a := newDisplayTestApp(t, drv)
	vm, err := drv.Show(t.Context(), "raw")
	if err != nil {
		t.Fatal(err)
	}
	if phase, err := a.effectiveVMPhaseStrict(vm); err == nil || phase != "" || !strings.Contains(err.Error(), "installation phase") {
		t.Fatalf("RAW boot phase = %q, %v", phase, err)
	}
}

func TestStambhaAutomationRequiresSupportedConsoleAndKnownPhase(t *testing.T) {
	vm := driver.VMInfo{
		DriverID: driver.BuiltinStambhaDriverID, Name: "arm-guest", State: "running",
		Capabilities: []string{"guest.arm64"}, DriverData: map[string]any{"usb_image": "boot.raw"},
	}
	a, mgr, dataRoot := newHardeningTestApp(t)
	drv := &stambhaAutomationTestDriver{stubMultiVMMacOSDriver{vms: []driver.VMInfo{vm}}}
	reg := mgr.Registry()
	if err := reg.Register(plugin.PluginDef{
		Manifest: plugin.Manifest{Schema: 1, ID: "test.stambha", Version: "1.0.0", Name: plugin.LocalizedText{EnUS: "Stambha"}},
		Source:   plugin.SourceBuiltin, Trust: plugin.TrustOfficial, Desired: true,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			sc.Registry().RegisterGuestDriver(sc, drv.ID(), drv)
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	const pid = "test.plugin.stambha"
	registerTestPluginWithPerms(t, mgr, pid, []string{"vm:read", "vm:screen", "qmp:write", "vm:control"}, true)
	a.driverRouter = driver.NewRouter(reg, func() string { return dataRoot })
	a.driverRouter.SetStateTable(a.vmStateTable)
	a.lifecycleSvc = vmlifecycle.New(reg, a.driverRouter, nil)
	a.confirm.emit = func(p ConfirmPrompt) {
		t.Error("unsupported auto-install requested confirmation")
		go func() { _ = a.ResolveConfirmRequest(p.ID, false, 0, false) }()
	}

	assertUnavailable := func(err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "unavailable for Stambha") {
			t.Fatalf("want unsupported auto-install, got %v", err)
		}
	}
	_, err := a.PreflightAutoInstall(pid, vm.DriverID, vm.Name, "")
	assertUnavailable(err)
	for _, id := range []string{vm.DriverID, ""} {
		_, err = a.StartAutoInstall(AutoInstallStartRequest{
			PluginID: pid, DriverID: id, VMName: vm.Name, Mode: "full", SLAAccepted: true, Password: "test-password",
		})
		assertUnavailable(err)
		_, err = a.ResumeAutoInstall(pid, id, vm.Name)
		assertUnavailable(err)
		_, err = a.resumeAutoInstallFromControl(t.Context(), pid, id, vm.Name)
		assertUnavailable(err)
	}
	key := vm.Ref().Key()
	if a.hasEphemeralVMAccess(pid, key) || a.hasActiveAgentSession(key) {
		t.Fatal("unsupported installation granted access or started a session")
	}
	if _, ok := a.lookupProtectedPhaseGrant(pid, key); ok {
		t.Fatal("unsupported installation granted protected-phase access")
	}
	a.grantEphemeralVMAccess(pid, key)
	raw, _ := json.Marshal(map[string]any{"vm": key})
	for _, handler := range []computerUseVMHandler{a.handleComputerUseVMRestart, a.handleComputerUseVMFinishInstall} {
		if _, err := handler(t.Context(), raw, mgr, pid); err == nil || !strings.Contains(err.Error(), "installation phase") {
			t.Fatalf("want unknown installation phase, got %v", err)
		}
	}
}

func (d *phaseErrorDriver) Phase(_ context.Context, _ string) (string, error) {
	return "", d.phaseErr
}

func TestEffectiveVMPhaseStrictAllowsMethodNotFoundAndFailsClosedOnOtherErrors(t *testing.T) {
	vm := driver.VMInfo{
		DriverID: driver.BuiltinReimsMacOSDriverID,
		Name:     "sidecar-vm",
		State:    "running",
	}
	makeApp := func(phaseErr error) *App {
		dataRoot := t.TempDir()
		drvReg := plugin.NewRegistry(nil)
		stub := &phaseErrorDriver{
			stubMultiVMMacOSDriver: stubMultiVMMacOSDriver{vms: []driver.VMInfo{vm}},
			phaseErr:               phaseErr,
		}
		if err := drvReg.Register(plugin.PluginDef{
			Manifest: plugin.Manifest{
				Schema:  1,
				ID:      "test.macos.driver.phaseerr",
				Version: "1.0.0",
				Name:    plugin.LocalizedText{EnUS: "Phase Err Driver"},
			},
			Source:  plugin.SourceBuiltin,
			Trust:   plugin.TrustOfficial,
			Desired: true,
			Activate: func(_ context.Context, sc *plugin.Scope) error {
				sc.Registry().RegisterGuestDriver(sc, driver.BuiltinReimsMacOSDriverID, stub)
				return nil
			},
		}); err != nil {
			t.Fatal(err)
		}
		drvReg.Reconcile(context.Background())
		return &App{driverRouter: driver.NewRouter(drvReg, func() string { return dataRoot })}
	}

	// Older sidecar without driver/phase (RPCMethodNotFound) must fall back to normal.
	a1 := makeApp(&plugin.RPCError{Code: plugin.RPCMethodNotFound, Message: "method not found"})
	phase, err := a1.effectiveVMPhaseStrict(vm)
	if err != nil || phase != driver.PhaseNormal {
		t.Fatalf("RPCMethodNotFound: got (%q, %v), want (%q, nil)", phase, err, driver.PhaseNormal)
	}

	// Real/transient error must fail closed.
	a2 := makeApp(context.DeadlineExceeded)
	if _, err := a2.effectiveVMPhaseStrict(vm); err == nil {
		t.Fatal("expected effectiveVMPhaseStrict to fail closed on transient error")
	}
}
