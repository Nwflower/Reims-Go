package journal

import (
	"errors"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestStoreRecreatesRemovedDirectory(t *testing.T) {
	s := NewStore(t.TempDir())
	j := NewSessionJournal("before")
	save := func() {
		t.Helper()
		if err := s.Save(&j); err != nil {
			t.Fatal(err)
		}
		got, exists, err := s.Load()
		if err != nil || !exists || got.SessionID != j.SessionID {
			t.Fatalf("load after save: exists=%v err=%v journal=%+v", exists, err, got)
		}
	}
	lockBoth := func() {
		t.Helper()
		session, err := s.TryAcquireSessionLock()
		if err != nil {
			t.Fatal(err)
		}
		defer session.Release()
		recovery, err := s.TryAcquireRecoveryLock()
		if err != nil {
			t.Fatal(err)
		}
		defer recovery.Release()
	}
	save()
	lockBoth()
	if err := os.RemoveAll(s.Dir()); err != nil {
		t.Fatal(err)
	}
	j.SessionID = "after"
	save()
	lockBoth()
	// Exercise lock creation first too, without a preceding Save to repair it.
	if err := os.RemoveAll(s.Dir()); err != nil {
		t.Fatal(err)
	}
	lockBoth()
	save()
}

func TestWALPhaseTransitionsAndImmutableRecoveryTimestamp(t *testing.T) {
	j := NewSessionJournal("nm-test-001")
	j.Reclaim.Apps = []AppReclaimEntry{
		{PID: 1001, CreateTime100ns: 12345, ImagePath: `C:\Program Files\App\app.exe`, Phase: WALIntentPending},
	}
	j.HostMutations.IndexAttrs = []IndexAttrEntry{
		{Path: `C:\ProgramData\Reims\vm1`, HadNotIndexed: false, Phase: WALIntentPending},
	}
	j.HostMutations.OneShotPhase = WALIntentPending

	// Valid 5-state progression for app, index attr, and one-shot token.
	for _, p := range []WALPhase{WALMutating, WALCommitted, WALRestorePending, WALRestored} {
		if err := j.TransitionAppPhase(0, p); err != nil {
			t.Fatalf("TransitionAppPhase(%s): %v", p, err)
		}
		if err := j.TransitionIndexAttrPhase(0, p); err != nil {
			t.Fatalf("TransitionIndexAttrPhase(%s): %v", p, err)
		}
		if err := j.TransitionOneShotPhase(p); err != nil {
			t.Fatalf("TransitionOneShotPhase(%s): %v", p, err)
		}
	}

	// Terminal restored phase MUST reject backward transitions.
	if err := j.TransitionAppPhase(0, WALRestorePending); !errors.Is(err, ErrInvalidWALTransition) {
		t.Fatalf("backward app transition = %v, want ErrInvalidWALTransition", err)
	}
	if err := j.TransitionIndexAttrPhase(0, WALCommitted); !errors.Is(err, ErrInvalidWALTransition) {
		t.Fatalf("backward index transition = %v, want ErrInvalidWALTransition", err)
	}
	if err := j.TransitionOneShotPhase(WALMutating); !errors.Is(err, ErrInvalidWALTransition) {
		t.Fatalf("backward one-shot transition = %v, want ErrInvalidWALTransition", err)
	}

	// Immutable recovery_started_at across recovery owner handover (Agent -> Watchdog -> Startup).
	j.BeginRecovery("agent", 133799040000000000)
	if j.RecoveryOwner != "agent" || j.RecoveryStartedAt != 133799040000000000 {
		t.Fatalf("initial BeginRecovery = (%q, %d)", j.RecoveryOwner, j.RecoveryStartedAt)
	}
	j.BeginRecovery("watchdog", 133799049999999999)
	if j.RecoveryOwner != "watchdog" {
		t.Fatalf("RecoveryOwner = %q, want watchdog", j.RecoveryOwner)
	}
	if j.RecoveryStartedAt != 133799040000000000 {
		t.Fatalf("RecoveryStartedAt overwritten to %d, must remain immutable 133799040000000000", j.RecoveryStartedAt)
	}
}

func TestUnknownBootKeepsTerminalSessionBinding(t *testing.T) {
	for _, boots := range [][2]int64{{0, 0}, {0, 42}, {42, 0}, {42, 42}} {
		j := SessionJournal{TSSessionID: 7, BootGeneration: boots[0]}
		if j.matchesTerminalSession(8, boots[1], true) || !j.matchesTerminalSession(7, boots[1], true) {
			t.Errorf("unexpected TS binding for boots %v", boots)
		}
	}
}

func TestRecoveryOwnerAfterRebootStillChecksProcesses(t *testing.T) {
	j := NewSessionJournal("reboot")
	if j.BootGeneration <= 0 {
		t.Skip("boot generation unavailable")
	}
	j.TSSessionID++
	if runtime.GOOS == "windows" {
		if !errors.Is(VerifyRecoveryOwner(&j, true), ErrJournalOwnerMismatch) {
			t.Fatal("same boot accepted different TS")
		}
		j.BootGeneration = 0
		if !errors.Is(VerifyRecoveryOwner(&j, true), ErrJournalOwnerMismatch) {
			t.Fatal("unknown boot accepted different TS")
		}
	}
	j.BootGeneration = BootGeneration() - 1
	if runtime.GOOS == "windows" && !errors.Is(j.VerifyOwner(), ErrJournalOwnerMismatch) {
		t.Fatal("live owner relaxed")
	}
	if err := j.VerifyRecoveryPreconditions(); err != nil {
		t.Fatal(err)
	}
	if err := j.SetCurrentAgentIdentity(); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(j.VerifyRecoveryPreconditions(), ErrAgentStillAlive) {
		t.Fatal("live agent bypassed")
	}
	j.VM.VMMPID, j.VM.CreateTime100ns = j.Agent.PID, j.Agent.CreateTime100ns
	j.Agent = ProcessIdentity{}
	if !errors.Is(j.VerifyRecoveryPreconditions(), ErrVMMStillAlive) {
		t.Fatal("live VMM bypassed")
	}
	j.UserSID += "different"
	if !errors.Is(VerifyRecoveryOwner(&j, true), ErrJournalOwnerMismatch) {
		t.Fatal("SID mismatch accepted")
	}
}

func TestStoreRetriesDirectoryCreationAfterFailure(t *testing.T) {
	store := NewStore(t.TempDir())
	if err := os.WriteFile(store.Dir(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	j := NewSessionJournal("mkdir-retry")
	if err := store.Save(&j); err == nil || store.dirReady.Load() {
		t.Fatalf("failed creation marked ready: %v", err)
	}
	if err := os.Remove(store.Dir()); err != nil {
		t.Fatal(err)
	}
	if err := store.Save(&j); err != nil || !store.dirReady.Load() {
		t.Fatalf("retry failed to cache directory: %v", err)
	}
}

func TestStoreDualLocksAndPreflightAdmission(t *testing.T) {
	store := NewStore(t.TempDir())
	if err := store.CheckPreflightClean(); err != nil {
		t.Fatalf("clean CheckPreflightClean: %v", err)
	}

	// Holding recovery_lock blocks preflight admission.
	recLock, err := store.TryAcquireRecoveryLock()
	if err != nil {
		t.Fatalf("TryAcquireRecoveryLock: %v", err)
	}
	if err := store.CheckPreflightClean(); !errors.Is(err, ErrRecoveryInProgress) {
		t.Fatalf("CheckPreflightClean under recovery_lock = %v, want ErrRecoveryInProgress", err)
	}
	recLock.Release()

	// Holding session_lock blocks preflight admission.
	sessLock, err := store.TryAcquireSessionLock()
	if err != nil {
		t.Fatalf("TryAcquireSessionLock: %v", err)
	}
	if err := store.CheckPreflightClean(); !errors.Is(err, ErrSessionActive) {
		t.Fatalf("CheckPreflightClean under session_lock = %v, want ErrSessionActive", err)
	}
	sessLock.Release()

	// Unfinished journal on disk blocks preflight admission even after locks release.
	j := NewSessionJournal("nm-crash-001")
	j.State = StateActiveGuest
	if err := store.Save(&j); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if err := store.CheckPreflightClean(); !errors.Is(err, ErrIncompleteJournal) {
		t.Fatalf("CheckPreflightClean with unfinished journal = %v, want ErrIncompleteJournal", err)
	}

	// Reload verifies schema v2 fields round-trip.
	loaded, exists, err := store.Load()
	if err != nil || !exists || loaded.SessionID != "nm-crash-001" || loaded.Schema != SchemaVersion {
		t.Fatalf("Load = (%+v, %v, %v)", loaded, exists, err)
	}

	// Completed journal with non-empty OneShotTokenID and EMPTY phase MUST still block admission.
	loaded.State = StateCompleted
	loaded.HostMutations.OneShotTokenID = "tok-empty-phase"
	loaded.HostMutations.OneShotPhase = ""
	if err := store.Save(loaded); err != nil {
		t.Fatalf("Save empty-phase one-shot: %v", err)
	}
	if err := store.CheckPreflightClean(); !errors.Is(err, ErrIncompleteJournal) {
		t.Fatalf("CheckPreflightClean with empty-phase non-empty token = %v, want ErrIncompleteJournal", err)
	}

	// Completed journal with pending items MUST still block preflight admission.
	loaded.HostMutations.OneShotTokenID = "tok-1"
	loaded.HostMutations.OneShotPhase = WALCommitted
	if err := store.Save(loaded); err != nil {
		t.Fatalf("Save completed-with-pending: %v", err)
	}
	if err := store.CheckPreflightClean(); !errors.Is(err, ErrIncompleteJournal) {
		t.Fatalf("CheckPreflightClean with pending one-shot = %v, want ErrIncompleteJournal", err)
	}

	// Completed journal with zero pending items allows preflight admission.
	loaded.HostMutations.OneShotPhase = WALRestored
	if err := store.Save(loaded); err != nil {
		t.Fatalf("Save completed: %v", err)
	}
	if err := store.CheckPreflightClean(); err != nil {
		t.Fatalf("CheckPreflightClean after completion: %v", err)
	}
}

func TestTicketStoreSingleUseAndTTL(t *testing.T) {
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	ts := NewTicketStore(30 * time.Second)
	ts.now = func() time.Time { return now }

	tok1, err := ts.Issue()
	if err != nil || len(tok1) != 64 {
		t.Fatalf("Issue = (%q, %v), want 64-hex 256-bit token", tok1, err)
	}
	if !ts.Consume(tok1) {
		t.Fatal("first Consume should succeed")
	}
	if ts.Consume(tok1) {
		t.Fatal("replayed Consume must fail")
	}

	tok2, err := ts.Issue()
	if err != nil {
		t.Fatalf("Issue tok2: %v", err)
	}
	now = now.Add(31 * time.Second)
	if ts.Consume(tok2) {
		t.Fatal("expired Consume must fail")
	}

	// Capacity bound prevents unbounded growth inside TTL window.
	for i := 0; i < maxActiveTickets; i++ {
		if _, err := ts.Issue(); err != nil {
			t.Fatalf("Issue #%d: %v", i, err)
		}
	}
	if _, err := ts.Issue(); !errors.Is(err, ErrTicketCapacityExceeded) {
		t.Fatalf("Issue past cap = %v, want ErrTicketCapacityExceeded", err)
	}
}

func TestOSIdentityAndProcessDeduplication(t *testing.T) {
	pid := uint32(os.Getpid())
	ct, ok := ProcessCreateTime100ns(pid)
	if !ok || ct <= 0 {
		t.Fatalf("ProcessCreateTime100ns(%d) = (%d, %v)", pid, ct, ok)
	}
	if alive, err := ProcessAliveCheck(pid, ct); err != nil || !alive {
		t.Fatal("expected current process alive with exact create time")
	}
	if alive, err := ProcessAliveCheck(pid, ct+1); err != nil || alive {
		t.Fatal("mismatched create time must report false")
	}

	img, err := NormalizedImagePath(pid)
	if err != nil || img == "" {
		t.Fatalf("NormalizedImagePath(%d) = (%q, %v)", pid, img, err)
	}
	// Searching since ct should find ourselves; searching strictly after ct should not.
	found, err := FindProcessesSince(img, ct, CurrentTSSessionID(), CurrentUserSID())
	if err != nil {
		t.Fatalf("FindProcessesSince: %v", err)
	}
	matchedSelf := false
	for _, m := range found {
		if m.PID == pid && m.CreateTime100ns == ct {
			matchedSelf = true
		}
	}
	if !matchedSelf {
		t.Fatalf("FindProcessesSince(%q) did not find current PID %d: %+v", img, pid, found)
	}

	if runtime.GOOS == "windows" {
		sid := CurrentUserSID()
		if !strings.HasPrefix(sid, "S-1-") {
			t.Fatalf("CurrentUserSID() = %q, want S-1-...", sid)
		}
		sddl, err := SameUserPipeSDDL(sid)
		if err != nil || !strings.Contains(sddl, sid) || !strings.Contains(sddl, "SY") {
			t.Fatalf("SameUserPipeSDDL = (%q, %v)", sddl, err)
		}
		if _, err := SameUserPipeSDDL("bad-sid"); err == nil {
			t.Fatal("expected error for invalid Windows SID")
		}
		if _, err := SameUserPipeSDDL(sid + ")(A;;GA;;;WD"); err == nil {
			t.Fatal("expected SDDL injection payload to be rejected")
		}
	}

	// VerifyRecoveryPreconditions fails closed on live Agent, live VMM, missing create time,
	// missing/mismatched SID, or zero TS session on Windows.
	j := NewSessionJournal("nm-live-check")
	j.Agent = ProcessIdentity{PID: pid, CreateTime100ns: ct}
	if err := j.VerifyRecoveryPreconditions(); !errors.Is(err, ErrAgentStillAlive) {
		t.Fatalf("VerifyRecoveryPreconditions(live agent) = %v, want ErrAgentStillAlive", err)
	}
	j.Agent = ProcessIdentity{PID: pid, CreateTime100ns: 0}
	if err := j.VerifyRecoveryPreconditions(); !errors.Is(err, ErrAgentStillAlive) {
		t.Fatalf("VerifyRecoveryPreconditions(zero create time agent) = %v, want ErrAgentStillAlive", err)
	}
	j.Agent = ProcessIdentity{}
	j.VM = VMRecord{VMMPID: pid, CreateTime100ns: ct}
	if err := j.VerifyRecoveryPreconditions(); !errors.Is(err, ErrVMMStillAlive) {
		t.Fatalf("VerifyRecoveryPreconditions(live vmm) = %v, want ErrVMMStillAlive", err)
	}
	j.VM = VMRecord{}
	j.UserSID = ""
	if err := j.VerifyRecoveryPreconditions(); !errors.Is(err, ErrJournalOwnerMismatch) {
		t.Fatalf("VerifyRecoveryPreconditions(empty SID) = %v, want ErrJournalOwnerMismatch", err)
	}
	j.UserSID = "S-1-5-21-0-0-0-99999"
	if err := j.VerifyRecoveryPreconditions(); !errors.Is(err, ErrJournalOwnerMismatch) {
		t.Fatalf("VerifyRecoveryPreconditions(other SID) = %v, want ErrJournalOwnerMismatch", err)
	}
	if runtime.GOOS == "windows" {
		j.UserSID = CurrentUserSID()
		j.TSSessionID = 0
		if err := j.VerifyRecoveryPreconditions(); !errors.Is(err, ErrJournalOwnerMismatch) {
			t.Fatalf("VerifyRecoveryPreconditions(zero TS session) = %v, want ErrJournalOwnerMismatch", err)
		}
	}
}
