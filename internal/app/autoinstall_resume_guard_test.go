package app

import (
	"context"
	"errors"
	"testing"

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
		cfg:       &config.Config{DataRoot: root, Locale: i18n.EnUS},
		pluginMgr: mgr1,
	}
	a.shell.controlGen = 1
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
	a.revokeProtectedPhaseGuarded(mgr1, "test.auto", vmKeyStr, "resume_failed", phaseTok1, guard1)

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
		cfg:       &config.Config{DataRoot: root, Locale: i18n.EnUS},
		pluginMgr: mgr,
	}
	a.shell.controlGen = 1
	a.shell.dataRootGen = 1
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
	_, watch1, ok, err := a.beginAutoInstallResumedSessionGuarded(mgr, "test.auto", vm, "Run1", "stage1", "sec", false, eph1, phase1, nil)
	if err != nil || !ok {
		t.Fatalf("session 1 setup failed: ok=%v err=%v", ok, err)
	}

	// End session 1 and create a brand-new session 2 on the same vmKey.
	a.endAgentSession(mgr, "test.auto", vmKeyStr, "session_ended")
	eph2, err := a.grantEphemeralVMAccessGuarded("test.auto", vmKeyStr, nil)
	if err != nil {
		t.Fatal(err)
	}
	phase2, err := a.grantProtectedPhaseGuarded(mgr, "test.auto", vmKeyStr, driver.PhaseInstaller, 0, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, watch2, ok, err := a.beginAutoInstallResumedSessionGuarded(mgr, "test.auto", vm, "Run2", "stage2", "sec", false, eph2, phase2, nil)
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
		cfg:       &config.Config{DataRoot: root2, Locale: i18n.EnUS},
		pluginMgr: mgr2,
	}
	a.shell.controlGen = 2
	a.shell.dataRootGen = 2
	vm := driver.VMInfo{DriverID: driver.BuiltinReimsMacOSDriverID, Name: "tahoe", Directory: t.TempDir()}
	vmKeyStr := vm.Ref().Key()

	eph2, err := a.grantEphemeralVMAccessGuarded("test.auto", vmKeyStr, nil)
	if err != nil {
		t.Fatal(err)
	}
	phase2, err := a.grantProtectedPhaseGuarded(mgr2, "test.auto", vmKeyStr, driver.PhaseInstaller, 0, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, ok, err := a.beginAutoInstallResumedSessionGuarded(mgr2, "test.auto", vm, "Gen2", "stage2", "sec", false, eph2, phase2, nil); err != nil || !ok {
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
	if err := a.stopAgentSessionGuarded(mgr1, vm.DriverID, vm.Name, guard1); !errors.Is(err, control.ErrHostNotReady) {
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
