package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/macos/guest"
	"github.com/Nwflower/reims-go/internal/macos/installer"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
)

func TestConfirmPromptEmitsResolvedOnTimeoutAndRejectsExpiredID(t *testing.T) {
	prevTimeout := confirmPromptTimeout
	confirmPromptTimeout = 40 * time.Millisecond
	t.Cleanup(func() { confirmPromptTimeout = prevTimeout })

	a := &App{cfg: &config.Config{DataRoot: t.TempDir()}}
	var emittedID string
	dismissed := make(chan ConfirmResolvedEvent, 2)
	a.confirm.emit = func(p ConfirmPrompt) { emittedID = p.ID }
	a.confirm.dismiss = func(id, reason string) {
		dismissed <- ConfirmResolvedEvent{ID: id, Reason: reason}
	}

	res, err := a.requestHostConfirm(context.Background(), nil, nil, "test.plugin", ConfirmPrompt{
		Kind:    "protected_phase",
		Title:   "Confirm",
		Message: "Allow?",
	})
	if err != nil {
		t.Fatalf("requestHostConfirm returned unexpected error on timeout: %v", err)
	}
	if res.Approved || res.Reason != "timeout" {
		t.Fatalf("expected timeout resolution, got %+v", res)
	}
	select {
	case ev := <-dismissed:
		if ev.ID != emittedID || ev.Reason != "timeout" {
			t.Fatalf("unexpected confirmDismiss event: %+v (want id=%q reason=timeout)", ev, emittedID)
		}
	case <-time.After(time.Second):
		t.Fatal("expected confirmDismiss to fire on timeout")
	}

	// Late user click on expired confirmation must return an error, not silent nil.
	if err := a.ResolveConfirmRequest(emittedID, true, 30, false); err == nil {
		t.Fatal("ResolveConfirmRequest must return error for expired/unknown ID")
	}
}

func TestEndAgentSessionRevokesProtectedPhaseOnNonCompletedExit(t *testing.T) {
	ct := newConsoleTestApp(t)
	a := ct.app
	const pid = "thirdparty.agent"
	vmKey := ct.ref.Key()

	// Non-ephemeral plugin starts session and holds an approved protected-phase grant.
	a.beginAgentSession(nil, pid, driver.VMInfo{
		DriverID: ct.ref.DriverID,
		Name:     ct.ref.Name,
	}, "Agent", "working", "auto", false)
	a.grantProtectedPhase(pid, vmKey, driver.PhaseInstaller, 30, false)
	if _, ok := a.lookupProtectedPhaseGrant(pid, vmKey); !ok {
		t.Fatal("expected protected phase grant active before session end")
	}

	// Ending with non-completed status (e.g. failed/stopped) must still revoke grant.
	a.sessions.mu.Lock()
	a.sessions.active[vmKey].status = "failed"
	a.sessions.mu.Unlock()
	a.endAgentSession(nil, pid, vmKey, "session_ended")

	if _, ok := a.lookupProtectedPhaseGrant(pid, vmKey); ok {
		t.Fatal("protected-phase grant must be revoked when non-ephemeral session ends non-completed")
	}
}

func TestProtectedPhaseDenialCooldownAndCrossPluginIsolation(t *testing.T) {
	prevCooldown := protectedPhaseDenialCooldown
	protectedPhaseDenialCooldown = 50 * time.Millisecond
	t.Cleanup(func() { protectedPhaseDenialCooldown = prevCooldown })

	ct := newConsoleTestApp(t)
	a := ct.app
	vmKey := ct.ref.Key()
	if err := os.WriteFile(filepath.Join(ct.vmRoot, "dev", "phase"), []byte(driver.PhaseInstaller), 0o644); err != nil {
		t.Fatal(err)
	}

	// Plugin B owns a completed overlay on this VM.
	a.sessions.mu.Lock()
	a.sessions.completedOverlays = map[string]completedOverlayEntry{
		vmKey: {pluginID: "plugin.b", driverID: ct.ref.DriverID, vmName: ct.ref.Name, pid: 1234},
	}
	a.sessions.mu.Unlock()

	// Plugin A denial must NOT wipe Plugin B's completed overlay.
	a.handlePluginPermissionDeniedForVM(nil, "plugin.a", vmKey, ct.ref.Name, "permission_denied")
	if !a.isCompletedOverlay(vmKey) {
		t.Fatal("Plugin A permission denial must not dismiss Plugin B's completed overlay")
	}

	// Denial cooldown blocks immediate retry spam, then expires so user can re-approve.
	prompts := make(chan ConfirmPrompt, 4)
	a.confirm.emit = func(p ConfirmPrompt) { prompts <- p }
	vmInfo := driver.VMInfo{DriverID: ct.ref.DriverID, Name: ct.ref.Name, Phase: driver.PhaseInstaller}
	a.recordProtectedPhaseDenialGuarded(nil, nil, "plugin.a", vmKey, ct.ref.Name, driver.PhaseInstaller, nil)
	if err := a.authorizeProtectedPhase(context.Background(), nil, "plugin.a", vmInfo, driver.PhaseInstaller, false, false); err == nil || !strings.Contains(err.Error(), "confirmation_denied") {
		t.Fatalf("expected confirmation_denied during cooldown, got %v", err)
	}
	time.Sleep(80 * time.Millisecond)
	if err := a.authorizeProtectedPhase(context.Background(), nil, "plugin.a", vmInfo, driver.PhaseInstaller, false, false); err == nil || !strings.Contains(err.Error(), "confirmation_required") {
		t.Fatalf("expected fresh confirmation_required after denial cooldown expired, got %v", err)
	}
	select {
	case p := <-prompts:
		_ = a.ResolveConfirmRequest(p.ID, true, 30, false)
	case <-time.After(time.Second):
		t.Fatal("expected confirmation prompt after cooldown expired")
	}
}

func TestActiveAgentSessionsAndOverlayAccessRaceFree(t *testing.T) {
	a := &App{cfg: &config.Config{DataRoot: t.TempDir()}, pollWake: make(chan struct{}, 8)}
	vm := driver.VMInfo{DriverID: driver.BuiltinReimsMacOSDriverID, Name: "race-vm"}
	vmKey := vm.Ref().Key()
	a.beginAgentSession(nil, "builtin.macos.autoinstall", vm, "Auto-Install", "stage1", "lock", true)

	var wg sync.WaitGroup
	stop := make(chan struct{})
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					_ = a.activeAgentSessions()
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			a.handlePhysicalUserTakeover(vmKey, "mouse_move")
			_ = a.PauseAgentSession(vm.DriverID, vm.Name)
			_ = a.ResumeAgentSession(vm.DriverID, vm.Name)
			a.syncAutoInstallSessionProgress(vmKey, "builtin.macos.autoinstall", "stage2", "working")
		}
		close(stop)
	}()
	wg.Wait()
	a.closeAgentSessions()
}

func TestResumeAutoInstallCreatesSessionAndWatcherWithoutLiveSession(t *testing.T) {
	dataRoot := t.TempDir()
	cfg := config.Default()
	cfg.DataRoot = dataRoot
	a := &App{cfg: cfg, pollWake: make(chan struct{}, 4)}

	var mgr *plugin.Manager
	var err error
	mgr, err = plugin.NewManager(plugin.ManagerOptions{
		DataRoot:    dataRoot,
		HostVersion: "0.3.0",
		HostHandlers: func(pluginID string) map[string]plugin.RPCRequestHandler {
			return a.hostAPISvc().Handlers(mgr, pluginID)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	a.pluginMgr = mgr

	const testPlugin = "test.resume.autoinstall"
	const vmName = "resume-vm"
	vmKey := vmKeyForDriver(driver.BuiltinReimsMacOSDriverID, vmName)

	ep := &stubInProcessAutoInstallEndpoint{
		onCall: func(method string, params any) (any, error) {
			switch method {
			case "autoinstall/resume":
				return map[string]any{
					"vm":                     vmKey,
					"stage":                  "stage3_install_wait",
					"status":                 "running",
					"save_unlock_credential": false,
				}, nil
			case "autoinstall/status":
				return map[string]any{
					"vm":     vmKey,
					"stage":  "stage6_desktop_ready",
					"status": "completed",
				}, nil
			default:
				return map[string]any{"ok": true}, nil
			}
		},
	}
	if err := mgr.Registry().Register(plugin.PluginDef{
		Manifest: plugin.Manifest{
			Schema:      1,
			ID:          testPlugin,
			Version:     "1.0.0",
			Name:        plugin.LocalizedText{EnUS: "Stub AutoInstall"},
			Permissions: []string{"vm:read", "vm:screen", "qmp:write", "vm:control"},
			Contributes: plugin.Contributes{
				AutoInstallers: []plugin.AutoInstallerContribution{{
					ID:            "stub",
					Title:         plugin.LocalizedText{EnUS: "Stub AutoInstall"},
					GuestFamilies: []string{"macos"},
				}},
			},
		},
		Source:              plugin.SourceBuiltin,
		Trust:               plugin.TrustOfficial,
		Desired:             true,
		ApprovedPermissions: []string{"vm:read", "vm:screen", "qmp:write", "vm:control"},
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			sc.Registry().RegisterInProcessEndpoint(sc, ep)
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	mgr.Registry().Reconcile(context.Background())

	prevInterval := autoInstallWatchInterval
	autoInstallWatchInterval = 15 * time.Millisecond
	t.Cleanup(func() { autoInstallWatchInterval = prevInterval })

	if _, err := a.ResumeAutoInstall(testPlugin, driver.BuiltinReimsMacOSDriverID, vmName); err != nil {
		t.Fatalf("ResumeAutoInstall: %v", err)
	}
	if !a.hasActiveAgentSessionOwnedBy(vmKey, testPlugin) {
		t.Fatal("ResumeAutoInstall without prior live session must establish an active Agent session")
	}
	if _, ok := a.lookupProtectedPhaseGrant(testPlugin, vmKey); !ok {
		t.Fatal("ResumeAutoInstall without prior live session must establish protected-phase grant")
	}

	// Watcher must poll status=completed and tear down the session + grant cleanly.
	waitFor(t, "watcher ends resumed session on completion", func() bool {
		return !a.hasActiveAgentSession(vmKey)
	})
	if _, ok := a.lookupProtectedPhaseGrant(testPlugin, vmKey); ok {
		t.Fatal("protected-phase grant must be revoked after watched resumed session completes")
	}
}

type stubInProcessAutoInstallEndpoint struct {
	onCall func(method string, params any) (any, error)
}

func (s *stubInProcessAutoInstallEndpoint) Call(_ context.Context, method string, params any, out any) error {
	if s.onCall == nil {
		return errors.New("no handler")
	}
	res, err := s.onCall(method, params)
	if err != nil {
		return err
	}
	if out != nil {
		b, err := json.Marshal(res)
		if err != nil {
			return err
		}
		return json.Unmarshal(b, out)
	}
	return nil
}

func (s *stubInProcessAutoInstallEndpoint) Notify(string, any) {}

func TestProvisionReadyMarkerPersistsAcrossResetAndClearsOnFinishInstall(t *testing.T) {
	vmDir := t.TempDir()
	vmKey := vmKeyForDriver(driver.BuiltinReimsMacOSDriverID, "persist-ready")
	a := &App{
		vm: vmInventoryController{
			pendingChanges: map[string][]PendingChange{},
			lastVMs: []driver.VMListItem{{
				DriverID: driver.BuiltinReimsMacOSDriverID,
				Name:     "persist-ready",
				Dir:      vmDir,
				State:    "running",
			}},
		},
	}

	installer.WriteProvisionReadyMarker(vmDir)
	// Boot telemetry reset must retain serial:provision_ready while marker exists.
	a.resetTelemetryForBoot(vmKey, vmDir)
	keys := a.provisionReadyVMKeys()
	found := false
	for _, k := range keys {
		if k == vmKey {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected %q in provisionReadyVMKeys after resetTelemetryForBoot, got %v", vmKey, keys)
	}

	// Even with empty in-memory telemetry (after app restart), provisionReadyVMKeys finds persisted marker.
	a.obs.telemetryMu.Lock()
	a.obs.vmTelemetry = nil
	a.obs.telemetryMu.Unlock()
	keys = a.provisionReadyVMKeys()
	found = false
	for _, k := range keys {
		if k == vmKey {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected %q in provisionReadyVMKeys after app restart, got %v", vmKey, keys)
	}

	// applyFinishInstallResult mirrors pendingChanges and clears serial:provision_ready.
	installer.ClearProvisionReadyMarker(vmDir)
	a.recordTelemetryMilestone(vmKey, "serial:provision_ready")
	a.applyFinishInstallResult(driver.BuiltinReimsMacOSDriverID, "persist-ready", map[string]any{
		"running":           true,
		"installer_ejected": true,
		"network_enabled":   true,
		"upgraded_nvme":     true,
		"recovery_pending":  true,
	})
	a.mu.Lock()
	pending := a.vm.pendingChanges[vmKey]
	a.mu.Unlock()
	if len(pending) != 4 {
		t.Fatalf("expected 4 pendingChanges mirrored from finish_install result, got %+v", pending)
	}
	if len(a.provisionReadyVMKeys()) != 0 {
		t.Fatalf("expected serial:provision_ready cleared after finish_install, got %v", a.provisionReadyVMKeys())
	}
}

func TestBuiltinAutoInstallPluginSettingsKeyNormalization(t *testing.T) {
	dataRoot := t.TempDir()
	cfg := config.Default()
	cfg.DataRoot = dataRoot
	a := &App{cfg: cfg, pollWake: make(chan struct{}, 4)}

	mgr, err := plugin.NewManager(plugin.ManagerOptions{
		DataRoot:    dataRoot,
		HostVersion: "0.3.0",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	a.pluginMgr = mgr
	cb := builtin.HostCallbacks{
		GetConfig:     func() config.Config { return *cfg },
		PluginDataDir: mgr.Layout().DataDir,
		PluginLogPath: mgr.Layout().LogPath,
		CallHostAPI:   mgr.CallHostAPI,
	}
	_ = builtin.RegisterAll(mgr.Registry(), cb, mgr.DesiredFor)
	_ = guest.Register(mgr.Registry(), cb, mgr.DesiredFor)
	mgr.Registry().Reconcile(context.Background())

	vmKey := vmKeyForDriver(driver.BuiltinReimsMacOSDriverID, "norm-vm")
	if got := a.normalizeVMKey("norm-vm"); got != vmKey {
		t.Fatalf("normalizeVMKey(unprefixed) = %q, want %q", got, vmKey)
	}
	if got := a.normalizeVMKey(vmKey); got != vmKey {
		t.Fatalf("normalizeVMKey(prefixed) = %q, want %q", got, vmKey)
	}
}

func TestRestartMacOSVMLockedDoesNotForceStopOnNonTimeoutError(t *testing.T) {
	a := &App{cfg: &config.Config{DataRoot: t.TempDir()}}
	stopped, err := a.restartMacOSVMLocked(context.Background(), "demo", 5*time.Second)
	if stopped {
		t.Fatal("expected stopped=false when graceful stop fails with non-timeout error")
	}
	if err == nil || !strings.Contains(err.Error(), "graceful stop before restart") {
		t.Fatalf("expected wrapped non-timeout graceful stop error, got %v", err)
	}
}
