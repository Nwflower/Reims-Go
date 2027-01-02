package app

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/control"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/plugin"
)

// TestOrphanedPreSessionGrantsCannotSurviveReload proves that a gen-1 ephemeral
// or protected-phase grant written before any session exists cannot remain
// valid after reload even if gen-2 writes nothing on that key, and that exact
// non-zero token rollback cleans up the orphaned record cleanly.
func TestOrphanedPreSessionGrantsCannotSurviveReload(t *testing.T) {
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

	vmKeyStr := driver.NewVMRef(driver.BuiltinReimsMacOSDriverID, "tahoe").Key()
	guard1 := &controlResumeGuard{
		mgr:          mgr1,
		controlGen:   1,
		dataRootGen:  1,
		session:      "sess-g1",
		sessionGen:   1,
		sessionGenOK: true,
	}

	ephTok1, err := a.grantEphemeralVMAccessGuarded("test.auto", vmKeyStr, guard1)
	if err != nil || ephTok1 == 0 {
		t.Fatalf("grantEphemeralVMAccessGuarded = (%d, %v)", ephTok1, err)
	}
	phaseTok1, err := a.grantProtectedPhaseGuarded(mgr1, "test.auto", vmKeyStr, driver.PhaseInstaller, 0, true, guard1)
	if err != nil || phaseTok1 == 0 {
		t.Fatalf("grantProtectedPhaseGuarded = (%d, %v)", phaseTok1, err)
	}

	// Advance controlGen without gen-2 overwriting the key and without any session.
	a.mu.Lock()
	a.bumpControlGenLocked()
	a.mu.Unlock()

	// Exact-token rollback must remove the orphaned gen-1 records even though guard1 is stale.
	a.revokeEphemeralVMAccessGuarded("test.auto", vmKeyStr, ephTok1, guard1)
	a.revokeProtectedPhase(phaseRevocation{mgr: mgr1, pluginID: "test.auto", vmKey: vmKeyStr, token: phaseTok1, guard: guard1}, "resume_failed")

	a.sessions.mu.Lock()
	remEph := len(a.sessions.ephemeralVMAccess)
	a.sessions.mu.Unlock()
	a.confirm.mu.Lock()
	remPhase := len(a.confirm.protectedPhaseGrants)
	a.confirm.mu.Unlock()
	if remEph != 0 || remPhase != 0 {
		t.Fatalf("orphaned grants were not cleaned up by token rollback: eph=%d phase=%d", remEph, remPhase)
	}

	// Even WITHOUT rollback, a gen-2 read must reject and prune an older-gen grant.
	a.sessions.mu.Lock()
	a.writeEphemeralVMAccessLocked("test.auto", vmKeyStr, 1)
	a.sessions.mu.Unlock()
	if a.hasEphemeralVMAccess("test.auto", vmKeyStr) {
		t.Fatal("stale gen-1 ephemeral grant must not be valid under controlGen=2")
	}
	if a.computerUseVMAccessEnabled(mgr1, "test.auto", vmKeyStr) {
		t.Fatal("computerUseVMAccessEnabled accepted stale gen-1 ephemeral grant")
	}
}

// TestStaleWatcherCannotRevokeOrEndReplacementSession proves that watcher IDs
// are globally monotonic across sessions (never reset to 1) and that a stale
// watcher cannot update progress, revoke grants, or end a replacement session.
func TestStaleWatcherCannotRevokeOrEndReplacementSession(t *testing.T) {
	root := t.TempDir()
	mgr, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: root, HostVersion: "0.3.0"})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()

	a := &App{
		cfg:              &config.Config{DataRoot: root, Locale: i18n.EnUS},
		pluginGeneration: pluginGeneration{pluginMgr: mgr},
	}
	a.controlGen = 1
	a.shell.dataRootGen = 1
	vm := driver.VMInfo{DriverID: driver.BuiltinReimsMacOSDriverID, Name: "tahoe", Directory: t.TempDir()}
	vmKeyStr := vm.Ref().Key()

	if _, err := a.grantEphemeralVMAccessGuarded("test.auto", vmKeyStr, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := a.grantProtectedPhaseGuarded(mgr, "test.auto", vmKeyStr, driver.PhaseInstaller, 0, true, nil); err != nil {
		t.Fatal(err)
	}
	_, watch1, ok, err := a.beginAgentSessionGuarded(mgr, "test.auto", vm, sessionOptions{autoInstall: true, armWatch: true, label: "Run1", stage: "stage1", secretKey: "sec", saveUnlock: false}, nil)
	if err != nil || !ok {
		t.Fatalf("session 1 setup failed: ok=%v err=%v", ok, err)
	}

	// End session 1 and create a brand-new session 2 on the same vmKey.
	a.endAgentSession(mgr, "test.auto", vmKeyStr, "session_ended")
	if _, err := a.grantEphemeralVMAccessGuarded("test.auto", vmKeyStr, nil); err != nil {
		t.Fatal(err)
	}
	phase2, err := a.grantProtectedPhaseGuarded(mgr, "test.auto", vmKeyStr, driver.PhaseInstaller, 0, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, watch2, ok, err := a.beginAgentSessionGuarded(mgr, "test.auto", vm, sessionOptions{autoInstall: true, armWatch: true, label: "Run2", stage: "stage2", secretKey: "sec", saveUnlock: false}, nil)
	if err != nil || !ok {
		t.Fatalf("session 2 setup failed: ok=%v err=%v", ok, err)
	}
	if watch2 <= watch1 {
		t.Fatalf("new session watchID = %d, must be strictly greater than prior watchID %d", watch2, watch1)
	}

	// Stale watcher 1 returning late must neither mutate session 2 nor revoke its grants.
	if a.syncAutoInstallSessionProgressForWatch(vmKeyStr, "test.auto", watch1, "stale_stage", "stale_msg") {
		t.Fatal("stale watcher 1 updated session 2 progress")
	}
	if a.finishAutoInstallSessionForWatch(mgr, "test.auto", vmKeyStr, watch1, "sec", true, "failed", "stale", "autoinstall_failed", false) {
		t.Fatal("stale watcher 1 finished session 2")
	}
	if !a.hasActiveAgentSessionOwnedBy(vmKeyStr, "test.auto") {
		t.Fatal("session 2 was ended by stale watcher 1")
	}
	if !a.hasEphemeralVMAccess("test.auto", vmKeyStr) {
		t.Fatal("session 2 ephemeral grant was revoked by stale watcher 1")
	}
	if g, ok := a.lookupProtectedPhaseGrant("test.auto", vmKeyStr); !ok || g.token != phase2 {
		t.Fatalf("session 2 protected phase grant corrupted: (%+v, %v)", g, ok)
	}
}

// TestStaleControlStopCannotCancelNewGenerationSession proves that a stop
// request admitted in generation 1 cannot stop a generation 2 session or call
// generation 2's plugin manager after a reload.
func TestStaleControlStopCannotCancelNewGenerationSession(t *testing.T) {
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
		cfg:              &config.Config{DataRoot: root2, Locale: i18n.EnUS},
		pluginGeneration: pluginGeneration{pluginMgr: mgr2},
	}
	a.controlGen = 2
	a.shell.dataRootGen = 2
	vm := driver.VMInfo{DriverID: driver.BuiltinReimsMacOSDriverID, Name: "tahoe", Directory: t.TempDir()}
	vmKeyStr := vm.Ref().Key()

	if _, err := a.grantEphemeralVMAccessGuarded("test.auto", vmKeyStr, nil); err != nil {
		t.Fatal(err)
	}
	phase2, err := a.grantProtectedPhaseGuarded(mgr2, "test.auto", vmKeyStr, driver.PhaseInstaller, 0, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, ok, err := a.beginAgentSessionGuarded(mgr2, "test.auto", vm, sessionOptions{autoInstall: true, armWatch: true, label: "Gen2", stage: "stage2", secretKey: "sec", saveUnlock: false}, nil); err != nil || !ok {
		t.Fatalf("gen2 session setup failed: ok=%v err=%v", ok, err)
	}

	// Case 1: Control stop carrying gen-1 session tag rejected immediately at entry.
	staleCtx := control.WithSessionGen(control.WithSession(context.Background(), "sess-g1"), 1)
	if err := a.stopAutoInstallFromControl(staleCtx, "test.auto", vm.DriverID, vm.Name); !errors.Is(err, control.ErrHostNotReady) {
		t.Fatalf("stopAutoInstallFromControl err = %v, want ErrHostNotReady", err)
	}
	// Case 2: Control stop that passed entry in gen-1 then raced reload before commit.
	guard1 := &controlResumeGuard{
		mgr:          mgr1,
		controlGen:   1,
		dataRootGen:  1,
		session:      "sess-g1",
		sessionGen:   1,
		sessionGenOK: true,
	}
	if err := a.stopAgentSessionGuarded(mgr1, vm.DriverID, vm.Name, guard1, 0); !errors.Is(err, control.ErrHostNotReady) {
		t.Fatalf("stopAgentSessionGuarded err = %v, want ErrHostNotReady", err)
	}
	if !a.hasActiveAgentSessionOwnedBy(vmKeyStr, "test.auto") {
		t.Fatal("gen-2 session was canceled by stale gen-1 stop")
	}
	if !a.hasEphemeralVMAccess("test.auto", vmKeyStr) {
		t.Fatal("gen-2 ephemeral grant was revoked by stale gen-1 stop")
	}
	if g, ok := a.lookupProtectedPhaseGrant("test.auto", vmKeyStr); !ok || g.token != phase2 {
		t.Fatalf("gen-2 phase grant was revoked by stale gen-1 stop: (%+v, %v)", g, ok)
	}
}

// TestPendingNonBlockingConfirmCannotGrantAfterReload proves that a non-blocking
// protected-phase confirmation dialog opened before a plugin/data-root reload
// cannot commit a grant under the new generation if resolved late.
func TestPendingNonBlockingConfirmCannotGrantAfterReload(t *testing.T) {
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

	promptCh := make(chan ConfirmPrompt, 1)
	a.confirm.emit = func(p ConfirmPrompt) {
		promptCh <- p
	}

	vm := driver.VMInfo{
		DriverID:  driver.BuiltinReimsMacOSDriverID,
		Name:      "tahoe",
		Directory: t.TempDir(),
		Phase:     driver.PhaseInstaller,
	}
	vmKeyStr := vm.Ref().Key()
	err = a.authorizeProtectedPhase(context.Background(), mgr1, "test.auto", vm, driver.PhaseInstaller, false, true)
	if err == nil {
		t.Fatal("expected confirmation_required on non-blocking protected-phase prompt")
	}
	p := <-promptCh

	// Reload into Gen 2 before the user clicks approve on the Gen 1 dialog.
	a.mu.Lock()
	a.cfg = &config.Config{DataRoot: root2, Locale: i18n.EnUS}
	a.pluginMgr = mgr2
	a.controlGen = 2
	a.shell.dataRootGen = 2
	a.mu.Unlock()

	if err := a.ResolveConfirmRequest(p.ID, true, 30, true); err != nil {
		t.Fatalf("ResolveConfirmRequest: %v", err)
	}
	// Wait briefly for the non-blocking goroutine to finish handling the resolution.
	for i := 0; i < 40; i++ {
		a.confirm.mu.Lock()
		_, inFlight := a.confirm.protectedPhaseInFlight[phaseGrantKey{pluginID: "test.auto", vmKey: vmKeyStr}]
		a.confirm.mu.Unlock()
		if !inFlight {
			break
		}
		select {
		case <-t.Context().Done():
			t.Fatal("test canceled")
		default:
		}
	}
	if g, ok := a.lookupProtectedPhaseGrant("test.auto", vmKeyStr); ok {
		t.Fatalf("stale gen-1 confirm dialog granted phase auth under gen-2: %+v", g)
	}
}

// TestReissuedGrantsSyncActiveSessionTokensAndRevokeOnEnd proves that
// re-issuing ephemeral or protected-phase grants while a session is already
// active atomically updates the session's tokens so ending or stopping the
// session revokes the latest grants cleanly.
func TestReissuedGrantsSyncActiveSessionTokensAndRevokeOnEnd(t *testing.T) {
	root := t.TempDir()
	mgr, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: root, HostVersion: "0.3.0"})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()

	a := &App{
		cfg:              &config.Config{DataRoot: root, Locale: i18n.EnUS},
		pluginGeneration: pluginGeneration{pluginMgr: mgr},
	}
	a.controlGen = 1
	vm := driver.VMInfo{DriverID: driver.BuiltinReimsMacOSDriverID, Name: "tahoe", Directory: t.TempDir()}
	vmKeyStr := vm.Ref().Key()

	eph1, err := a.grantEphemeralVMAccessGuarded("test.auto", vmKeyStr, nil)
	if err != nil {
		t.Fatal(err)
	}
	phase1, err := a.grantProtectedPhaseGuarded(mgr, "test.auto", vmKeyStr, driver.PhaseInstaller, 0, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, ok, err := a.beginAgentSessionGuarded(mgr, "test.auto", vm, sessionOptions{autoInstall: true, armWatch: true, label: "Run", stage: "stage1", secretKey: "", saveUnlock: false}, nil); err != nil || !ok {
		t.Fatalf("begin session failed: ok=%v err=%v", ok, err)
	}

	// Re-issue both ephemeral (hadSession=true resume) and phase (cold-start) grants.
	eph2, err := a.grantEphemeralVMAccessGuarded("test.auto", vmKeyStr, nil)
	if err != nil || eph2 == eph1 {
		t.Fatalf("re-issued ephemeral token = (%d, %v), want distinct from %d", eph2, err, eph1)
	}
	a.grantProtectedPhase("test.auto", vmKeyStr, driver.PhaseInstaller, 0, true)

	a.sessions.mu.Lock()
	sess := a.sessions.active[vmKeyStr]
	gotEphTok := sess.ephemeralToken
	gotPhaseTok := sess.phaseToken
	a.sessions.mu.Unlock()
	if gotEphTok != eph2 || gotPhaseTok <= phase1 {
		t.Fatalf("active session tokens not synced: eph=%d (want %d), phase=%d (want > %d)", gotEphTok, eph2, gotPhaseTok, phase1)
	}

	a.endAgentSession(mgr, "test.auto", vmKeyStr, "session_ended")
	if a.hasEphemeralVMAccess("test.auto", vmKeyStr) {
		t.Fatal("re-issued ephemeral grant leaked after endAgentSession")
	}
	if g, ok := a.lookupProtectedPhaseGrant("test.auto", vmKeyStr); ok {
		t.Fatalf("re-issued phase grant leaked after endAgentSession: %+v", g)
	}
}

// TestClosedPluginManagerRefusesStaleStateOverwriteAfterSameDirReload proves
// that once an outgoing plugin.Manager is closed during a same-directory reload,
// a late SetSettings call on the old manager returns ErrManagerClosed and
// cannot overwrite settings persisted by the new manager in plugins/state.json.
func TestClosedPluginManagerRefusesStaleStateOverwriteAfterSameDirReload(t *testing.T) {
	root := t.TempDir()
	mgr1, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: root, HostVersion: "0.3.0"})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr1.SetSettings("test.auto", "vm1", map[string]any{"k": "v1"}); err != nil {
		mgr1.Close()
		t.Fatal(err)
	}
	// Same-directory reload closes mgr1 before constructing mgr2.
	mgr1.Close()

	mgr2, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: root, HostVersion: "0.3.0"})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr2.Close()
	if err := mgr2.SetSettings("test.auto", "vm1", map[string]any{"k": "v2"}); err != nil {
		t.Fatal(err)
	}

	// Late stale-manager write (e.g. post-detach secret clear) must fail closed.
	if err := mgr1.SetSettings("test.auto", "vm1", map[string]any{"k": ""}); !errors.Is(err, plugin.ErrManagerClosed) {
		t.Fatalf("closed mgr1.SetSettings err = %v, want ErrManagerClosed", err)
	}

	// Re-read state.json via a fresh manager to confirm disk state still has "v2".
	verifyMgr, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: root, HostVersion: "0.3.0"})
	if err != nil {
		t.Fatal(err)
	}
	defer verifyMgr.Close()
	got := verifyMgr.GetSettings("test.auto", "vm1", false)["k"]
	if got != "v2" {
		t.Fatalf("persisted setting k = %v, want v2", got)
	}
}

// TestStaleDenialAndLateConfirmEnqueueCannotAffectNewGeneration proves that:
//  1. A stale gen-1 denial/error cannot detach or revoke a gen-2 session.
//  2. After shutdownPlugins/cancelPendingConfirmations clears the confirm
//     queue, a stale gen-1 requestHostConfirmGuarded cannot re-enqueue into
//     pending or emit a stale dialog.
//  3. startVMGuarded rejects a stale gen-1 guard after reload.
func TestStaleDenialAndLateConfirmEnqueueCannotAffectNewGeneration(t *testing.T) {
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

	vm := driver.VMInfo{DriverID: driver.BuiltinReimsMacOSDriverID, Name: "tahoe", Directory: filepath.Join(root1, "vms", "tahoe")}
	vmKeyStr := vm.Ref().Key()
	guard1 := a.capturePluginGenGuard(mgr1)
	guard1.vmRef = vm.Ref()
	guard1.vmDir = vm.Directory

	// Shut down Gen 1 plugins (clears pending confirmations + bumps controlGen) and install Gen 2.
	a.shutdownPlugins()
	a.mu.Lock()
	a.cfg = &config.Config{DataRoot: root2, Locale: i18n.EnUS}
	a.pluginMgr = mgr2
	a.shell.dataRootGen = 2
	a.bumpControlGenLocked()
	a.mu.Unlock()

	emitted := 0
	a.confirm.emit = func(ConfirmPrompt) { emitted++ }

	// Late gen-1 confirm must refuse to enqueue into pending or emit UI dialog.
	if _, err := a.requestHostConfirmGuarded(context.Background(), mgr1.Broker(), mgr1.Registry(), "test.auto", ConfirmPrompt{Kind: "protected_phase"}, guard1); !errors.Is(err, control.ErrHostNotReady) {
		t.Fatalf("late gen-1 requestHostConfirmGuarded err = %v, want ErrHostNotReady", err)
	}
	a.confirm.mu.Lock()
	pendingCount := len(a.confirm.pending)
	inFlightCount := len(a.confirm.protectedPhaseInFlight)
	a.confirm.mu.Unlock()
	if emitted != 0 || pendingCount != 0 || inFlightCount != 0 {
		t.Fatalf("stale confirm leaked after cancelPendingConfirmations: emitted=%d pending=%d inFlight=%d", emitted, pendingCount, inFlightCount)
	}

	// Establish a live Gen 2 session + grants on the same vmKey.
	if _, err := a.grantEphemeralVMAccessGuarded("test.auto", vmKeyStr, nil); err != nil {
		t.Fatal(err)
	}
	phase2, err := a.grantProtectedPhaseGuarded(mgr2, "test.auto", vmKeyStr, driver.PhaseInstaller, 0, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, ok, err := a.beginAgentSessionGuarded(mgr2, "test.auto", vm, sessionOptions{autoInstall: true, armWatch: true, label: "Gen2", stage: "stage1", secretKey: "sec", saveUnlock: false}, nil); err != nil || !ok {
		t.Fatalf("gen2 session setup failed: ok=%v err=%v", ok, err)
	}

	// Stale Gen 1 denial and permission-denied cleanup must not touch Gen 2's session or grants.
	if a.recordProtectedPhaseDenialGuarded(mgr1, mgr1.Broker(), "test.auto", vmKeyStr, vm.Name, driver.PhaseInstaller, guard1, 0) {
		t.Fatal("stale gen-1 denial committed under gen-2")
	}
	a.handlePluginPermissionDeniedForVMGuarded(mgr1, "test.auto", vmKeyStr, vm.Name, "confirmation_denied", guard1, 0)
	if !a.hasActiveAgentSessionOwnedBy(vmKeyStr, "test.auto") {
		t.Fatal("stale gen-1 denial terminated gen-2 session")
	}
	if !a.hasEphemeralVMAccess("test.auto", vmKeyStr) {
		t.Fatal("stale gen-1 denial revoked gen-2 ephemeral grant")
	}
	if g, ok := a.lookupProtectedPhaseGrant("test.auto", vmKeyStr); !ok || g.denied || g.token != phase2 {
		t.Fatalf("gen-2 phase grant corrupted by stale denial: (%+v, %v)", g, ok)
	}

	// Stale Gen 1 cold-start, REIMSPROV lock, resume, and reverse-RPC session begin must all be rejected.
	if err := a.startVMGuarded(vm.DriverID, vm.Name, guard1); !errors.Is(err, control.ErrHostNotReady) {
		t.Fatalf("stale gen-1 startVMGuarded err = %v, want ErrHostNotReady", err)
	}
	if _, err := a.beginVMStartGuarded(guard1); !errors.Is(err, control.ErrHostNotReady) {
		t.Fatalf("stale gen-1 beginVMStartGuarded err = %v, want ErrHostNotReady", err)
	}
	if err := a.resumeVMGuarded(vm.DriverID, vm.Name, guard1); !errors.Is(err, control.ErrHostNotReady) {
		t.Fatalf("stale gen-1 resumeVMGuarded err = %v, want ErrHostNotReady", err)
	}
	if _, _, _, err := a.beginAgentSessionGuarded(mgr1, "test.auto", vm, sessionOptions{label: "Gen1", stage: "stage1", policy: "lock", ephemeral: true}, guard1); !errors.Is(err, control.ErrHostNotReady) {
		t.Fatalf("stale gen-1 beginAgentSessionGuarded err = %v, want ErrHostNotReady", err)
	}
	a.sessions.mu.Lock()
	sessLabel := a.sessions.active[vmKeyStr].label
	a.sessions.mu.Unlock()
	if sessLabel != "Gen2" {
		t.Fatalf("gen-2 session label = %q after stale gen-1 beginAgentSessionGuarded, want Gen2", sessLabel)
	}
}

// TestManagerCloseWipesTempSecretBeforeFencingStateWrites proves that
// Manager.Close() runs DisposeAll (allowing stopAgentSessionsForInactivePlugins
// to erase temporary DPAPI passwords to plugins/state.json) BEFORE marking the
// manager closed and rejecting any later stale SetSettings writes.
func TestManagerCloseWipesTempSecretBeforeFencingStateWrites(t *testing.T) {
	root := t.TempDir()
	mgr1, err := plugin.NewManager(plugin.ManagerOptions{Secrets: testSecretStore(), DataRoot: root, HostVersion: "0.3.0"})
	if err != nil {
		t.Fatal(err)
	}
	const pid = "test.autoinstall.secret"
	if err := mgr1.Registry().Register(plugin.PluginDef{
		Manifest: plugin.Manifest{
			Schema:  1,
			ID:      pid,
			Version: "1.0.0",
			Name:    plugin.LocalizedText{EnUS: "Temp Secret Plugin"},
			Settings: &plugin.SettingsSchema{
				Scope: "vm",
				Properties: map[string]plugin.SettingProperty{
					"account_password": {Type: "string", Secret: true},
				},
			},
		},
		Source:  plugin.SourceBuiltin,
		Trust:   plugin.TrustOfficial,
		Desired: true,
	}); err != nil {
		t.Fatal(err)
	}
	mgr1.Registry().Reconcile(context.Background())

	a := &App{
		cfg:              &config.Config{DataRoot: root, Locale: i18n.EnUS},
		pluginGeneration: pluginGeneration{pluginMgr: mgr1},
	}
	mgr1.Registry().OnChange(func() {
		a.stopAgentSessionsForInactivePlugins(mgr1)
	})

	vm := driver.VMInfo{DriverID: driver.BuiltinReimsMacOSDriverID, Name: "tahoe", Directory: t.TempDir()}
	vmKeyStr := vm.Ref().Key()
	if err := mgr1.SetSettings(pid, vmKeyStr, map[string]any{"account_password": "TempPass123!"}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := a.beginAgentSessionGuarded(mgr1, pid, vm, sessionOptions{autoInstall: true, label: "Auto", stage: "stage1", mode: "full", secretKey: "account_password", saveUnlock: false}, nil); err != nil {
		t.Fatal(err)
	}

	// Close mgr1 (as shutdownPluginsLocked does during reload) and open mgr2 on the same root.
	mgr1.Close()

	mgr2, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: root, HostVersion: "0.3.0"})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr2.Close()
	if got := mgr2.GetSettings(pid, vmKeyStr, false)["account_password"]; got != "" && got != nil {
		t.Fatal("temporary password survived Manager.Close reload")
	}
	if err := mgr1.SetSettings(pid, vmKeyStr, map[string]any{"account_password": "stale"}); !errors.Is(err, plugin.ErrManagerClosed) {
		t.Fatalf("post-Close mgr1.SetSettings err = %v, want ErrManagerClosed", err)
	}
}

// TestConfirmEmitAndCancelPendingConfirmationsNeverReorder proves that
// cancelPendingConfirmations is strictly serialized with prompt emission via
// confirm.dispatchMu so a dismiss event can never overtake its request event.
func TestConfirmEmitAndCancelPendingConfirmationsNeverReorder(t *testing.T) {
	a := &App{cfg: &config.Config{DataRoot: t.TempDir(), Locale: i18n.EnUS}}
	var (
		mu      sync.Mutex
		events  []string
		emitHit = make(chan struct{})
		release = make(chan struct{})
	)
	a.confirm.emit = func(p ConfirmPrompt) {
		close(emitHit)
		<-release
		mu.Lock()
		events = append(events, "emit:"+p.ID)
		mu.Unlock()
	}
	a.confirm.dismiss = func(id, reason string) {
		mu.Lock()
		events = append(events, "dismiss:"+id+":"+reason)
		mu.Unlock()
	}

	reqDone := make(chan ConfirmResolution, 1)
	go func() {
		res, _ := a.requestHostConfirm(context.Background(), nil, nil, "test.auto", ConfirmPrompt{Kind: "protected_phase"})
		reqDone <- res
	}()

	select {
	case <-emitHit:
	case <-time.After(2 * time.Second):
		t.Fatal("confirm emit did not start")
	}

	cancelDone := make(chan struct{})
	go func() {
		a.cancelPendingConfirmations()
		close(cancelDone)
	}()

	// Give cancelPendingConfirmations a moment to block on dispatchMu, then release emit.
	time.Sleep(30 * time.Millisecond)
	close(release)

	select {
	case <-cancelDone:
	case <-time.After(2 * time.Second):
		t.Fatal("cancelPendingConfirmations did not finish")
	}
	select {
	case res := <-reqDone:
		if res.Approved || res.Reason != "canceled" {
			t.Fatalf("requestHostConfirm res = %+v, want canceled", res)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("requestHostConfirm did not exit after cancel")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(events) < 2 {
		t.Fatalf("expected emit followed by dismiss, got %v", events)
	}
	if events[0] != "emit:confirm-1" || events[1] != "dismiss:confirm-1:canceled" {
		t.Fatalf("confirm events reordered: got %v, want [emit:confirm-1 dismiss:confirm-1:canceled ...]", events)
	}
}

func TestDelayedStartRollbackLeavesReplacementSessionIntact(t *testing.T) {
	a := &App{cfg: config.Default()}
	vm := driver.VMInfo{DriverID: driver.BuiltinReimsMacOSDriverID, Name: "rollback", Directory: t.TempDir()}
	key := vm.Ref().Key()
	first, err := a.grantEphemeralVMAccessGuarded("first", key, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.beginAgentSession(nil, "first", vm, "", "", "auto", true)
	a.grantEphemeralVMAccess("next", key)
	a.grantProtectedPhase("next", key, driver.PhaseInstaller, 0, true)
	a.beginAgentSession(nil, "next", vm, "", "", "manual", true)
	if err := a.stopAgentSessionGuarded(nil, vm.DriverID, vm.Name, nil, first); err != nil {
		t.Fatal(err)
	}
	if !a.hasActiveAgentSessionOwnedBy(key, "next") || !a.hasEphemeralVMAccess("next", key) || a.hasEphemeralVMAccess("first", key) {
		t.Fatal("delayed rollback damaged replacement grants")
	}
	if _, ok := a.lookupProtectedPhaseGrant("next", key); !ok {
		t.Fatal("replacement phase grant missing")
	}
	a.closeAgentSessions(true)
}
