package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Nwflower/reims-go/internal/nativemode/budget"
	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/internal/nativemode/reclaim"
)

func TestRecoverRejectsActiveSessionLiveAgentPendingOneShotAndUnauthorizedApp(t *testing.T) {
	dataRoot := t.TempDir()
	store := journal.NewStore(dataRoot)

	// 1. Active session.lock MUST block independent recover.
	sessLock, err := store.TryAcquireSessionLock()
	if err != nil {
		t.Fatalf("TryAcquireSessionLock: %v", err)
	}
	j := journal.NewSessionJournal("nm-active")
	j.State = journal.StateActiveGuest
	if err := store.Save(&j); err != nil {
		t.Fatalf("Save: %v", err)
	}
	var out bytes.Buffer
	if err := run([]string{"recover", "--data-root", dataRoot}, &out); !errors.Is(err, journal.ErrSessionActive) {
		t.Fatalf("recover under active session.lock = %v, want ErrSessionActive", err)
	}
	sessLock.Release()

	// 2. Live Agent PID MUST block recover even after lock release.
	pid := uint32(os.Getpid())
	ct, _ := journal.ProcessCreateTime100ns(pid)
	j.Agent = journal.ProcessIdentity{PID: pid, CreateTime100ns: ct}
	if err := store.Save(&j); err != nil {
		t.Fatalf("Save live agent: %v", err)
	}
	if err := run([]string{"recover", "--data-root", dataRoot}, &out); !errors.Is(err, journal.ErrAgentStillAlive) {
		t.Fatalf("recover with live Agent = %v, want ErrAgentStillAlive", err)
	}
	j.Agent = journal.ProcessIdentity{}

	// 3. Pending OneShotTokenID (even with EMPTY phase!) MUST keep journal incomplete.
	j.HostMutations.OneShotTokenID = "one-shot-pending-token"
	j.HostMutations.OneShotPhase = ""
	if err := store.Save(&j); err != nil {
		t.Fatalf("Save pending one-shot: %v", err)
	}
	if err := run([]string{"recover", "--data-root", dataRoot}, &out); err == nil {
		t.Fatal("expected recover with unrevoked one-shot token (empty phase) to return error")
	}
	reloaded, _, _ := store.Load()
	if reloaded.State == journal.StateCompleted {
		t.Fatal("journal with unrevoked one-shot token must NOT be marked completed")
	}

	// 4. Unauthorized app in journal without --authorized-manifest MUST fail closed.
	j.HostMutations.OneShotTokenID = ""
	j.HostMutations.OneShotPhase = journal.WALRestored
	j.Reclaim.Apps = []journal.AppReclaimEntry{
		{PID: 999999, CreateTime100ns: 123, ImagePath: `C:\Apps\untrusted.exe`, Phase: journal.WALCommitted},
	}
	if err := store.Save(&j); err != nil {
		t.Fatalf("Save untrusted app: %v", err)
	}
	if err := run([]string{"recover", "--data-root", dataRoot}, &out); !errors.Is(err, reclaim.ErrUnauthorizedRelaunch) {
		t.Fatalf("recover untrusted app = %v, want ErrUnauthorizedRelaunch", err)
	}

	// 5. Unknown index-attr WAL phase MUST fail closed BEFORE mutating directory attributes.
	vmDir := filepath.Join(dataRoot, "vms", "vm-recover")
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		t.Fatalf("MkdirAll vmDir: %v", err)
	}
	j.Reclaim.Apps = nil
	j.HostMutations.IndexAttrs = []journal.IndexAttrEntry{
		{Path: vmDir, HadNotIndexed: false, Phase: journal.WALPhase("unknown_phase")},
	}
	if err := store.Save(&j); err != nil {
		t.Fatalf("Save unknown index phase: %v", err)
	}
	if err := run([]string{"recover", "--data-root", dataRoot}, &out); !errors.Is(err, journal.ErrInvalidWALTransition) {
		t.Fatalf("recover unknown index attr phase = %v, want ErrInvalidWALTransition", err)
	}

	// 6. Repeated tune-apply on the same VM dir MUST preserve the original HadNotIndexed
	//    without duplicating entries, and recover restores it cleanly.
	_ = store.Remove()
	origHad, err := budget.ReadDirNotContentIndexed(filepath.Join(dataRoot, "vms"), vmDir)
	if err != nil {
		t.Fatalf("ReadDirNotContentIndexed: %v", err)
	}
	out.Reset()
	if err := run([]string{"tune-apply", "--data-root", dataRoot, "--vm-dir", vmDir}, &out); err != nil {
		t.Fatalf("tune-apply #1: %v", err)
	}
	out.Reset()
	if err := run([]string{"tune-apply", "--data-root", dataRoot, "--vm-dir", vmDir}, &out); err != nil {
		t.Fatalf("tune-apply #2: %v", err)
	}
	reloaded, _, err = store.Load()
	if err != nil || len(reloaded.HostMutations.IndexAttrs) != 1 || reloaded.HostMutations.IndexAttrs[0].HadNotIndexed != origHad {
		t.Fatalf("repeated tune-apply mutated original WAL attr: %+v (want 1 entry had=%v)", reloaded.HostMutations.IndexAttrs, origHad)
	}
	out.Reset()
	if err := run([]string{"recover", "--data-root", dataRoot}, &out); err != nil {
		t.Fatalf("recover after repeated tune-apply: %v", err)
	}
	reloaded, _, err = store.Load()
	if err != nil || reloaded.State != journal.StateCompleted || reloaded.HostMutations.IndexAttrs[0].Phase != journal.WALRestored {
		t.Fatalf("post-recover journal = %+v, err=%v", reloaded, err)
	}
	finalHad, err := budget.ReadDirNotContentIndexed(filepath.Join(dataRoot, "vms"), vmDir)
	if err != nil || finalHad != origHad {
		t.Fatalf("dir attribute after recover = %v, want original %v (err=%v)", finalHad, origHad, err)
	}

	// 7. tune-apply on restore_pending MUST fail BEFORE mutating attributes;
	//    tune-apply on intent_pending MUST advance intent_pending -> mutating -> committed.
	jPhase := journal.NewSessionJournal("nm-tune-phase")
	jPhase.HostMutations.IndexAttrs = []journal.IndexAttrEntry{
		{Path: vmDir, HadNotIndexed: origHad, Phase: journal.WALRestorePending},
	}
	if err := store.Save(&jPhase); err != nil {
		t.Fatalf("Save restore_pending: %v", err)
	}
	if err := run([]string{"tune-apply", "--data-root", dataRoot, "--vm-dir", vmDir}, &out); !errors.Is(err, journal.ErrInvalidWALTransition) {
		t.Fatalf("tune-apply on restore_pending = %v, want ErrInvalidWALTransition", err)
	}
	afterRejected, err := budget.ReadDirNotContentIndexed(filepath.Join(dataRoot, "vms"), vmDir)
	if err != nil || afterRejected != origHad {
		t.Fatalf("rejected tune-apply mutated dir attr: got %v (err=%v), want %v", afterRejected, err, origHad)
	}

	jPhase.HostMutations.IndexAttrs[0].Phase = journal.WALIntentPending
	if err := store.Save(&jPhase); err != nil {
		t.Fatalf("Save intent_pending: %v", err)
	}
	out.Reset()
	if err := run([]string{"tune-apply", "--data-root", dataRoot, "--vm-dir", vmDir}, &out); err != nil {
		t.Fatalf("tune-apply on intent_pending: %v", err)
	}
	reloaded, _, err = store.Load()
	if err != nil || reloaded.HostMutations.IndexAttrs[0].Phase != journal.WALCommitted {
		t.Fatalf("after tune-apply(intent_pending) phase = %v, want committed (err=%v)", reloaded.HostMutations.IndexAttrs[0].Phase, err)
	}
	out.Reset()
	if err := run([]string{"recover", "--data-root", dataRoot}, &out); err != nil {
		t.Fatalf("recover after intent_pending tune-apply: %v", err)
	}
	reloaded, _, err = store.Load()
	if err != nil || reloaded.State != journal.StateCompleted || reloaded.HostMutations.IndexAttrs[0].Phase != journal.WALRestored {
		t.Fatalf("post-recover intent_pending journal = %+v, err=%v", reloaded, err)
	}
	finalHad2, err := budget.ReadDirNotContentIndexed(filepath.Join(dataRoot, "vms"), vmDir)
	if err != nil || finalHad2 != origHad {
		t.Fatalf("dir attribute after intent_pending recover = %v (err=%v), want %v", finalHad2, err, origHad)
	}
}

func TestProbeBudgetOverflowAndCgroupFreezeBinding(t *testing.T) {
	// Extreme graphics-pool-mib MUST saturate safely -> status=insufficient.
	var out bytes.Buffer
	if err := run([]string{"probe-budget", "--guest-ram-mib", "4096", "--graphics-pool-mib", "18446744073709551615"}, &out); err != nil {
		t.Fatalf("probe-budget: %v", err)
	}
	var res budget.Result
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatalf("unmarshal probe-budget: %v", err)
	}
	if res.Status == budget.StatusOK {
		t.Fatalf("extreme graphics-pool-mib must NEVER wrap to StatusOK: %+v", res)
	}

	// cgroup-check MUST reject traversal ("..") and empty target sets, and freeze ONLY verified dir.
	cgRoot := t.TempDir()
	self := "/user.slice/reims-native.slice/agent.scope"
	if err := run([]string{"cgroup-check", "--self-scope", self, "--target-scope", "/user.slice/app.slice/x.scope/.."}, &out); err == nil {
		t.Fatal("expected traversal scope to be rejected")
	}
	if err := run([]string{"cgroup-check", "--self-scope", self}, &out); err == nil {
		t.Fatal("expected empty target scope to be rejected")
	}

	scopeRel := "user.slice/app.slice/app-test-1.scope"
	cgDir := filepath.Join(cgRoot, filepath.FromSlash(scopeRel))
	if err := os.MkdirAll(cgDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	_ = os.WriteFile(filepath.Join(cgDir, "cgroup.freeze"), []byte("0\n"), 0o644)
	_ = os.WriteFile(filepath.Join(cgDir, "cgroup.events"), []byte("populated 1\nfrozen 1\n"), 0o644)
	out.Reset()
	if err := run([]string{"cgroup-check", "--self-scope", self, "--target-scope", "/" + scopeRel, "--cgroup-root", cgRoot, "--freeze"}, &out); err != nil {
		t.Fatalf("verified cgroup-check --freeze: %v", err)
	}
}

func TestWatchdogTakeoverCLIEnforcesCanonicalWALAndOneShot(t *testing.T) {
	dataRoot := t.TempDir()
	store := journal.NewStore(dataRoot)

	// 1. Unrevoked OneShotTokenID MUST cause watchdog-takeover to fail (never report takeover_completed).
	j := journal.NewSessionJournal("nm-wd-oneshot")
	j.State = journal.StateActiveGuest
	j.HostMutations.OneShotTokenID = "tok-still-active"
	j.HostMutations.OneShotPhase = journal.WALCommitted
	if err := store.Save(&j); err != nil {
		t.Fatalf("Save: %v", err)
	}
	var out bytes.Buffer
	if err := run([]string{"watchdog-takeover", "--data-root", dataRoot}, &out); err == nil {
		t.Fatal("watchdog-takeover must fail when OneShotTokenID cannot be revoked")
	}

	// 2. Mismatched SID journal MUST be rejected BEFORE takeover/termination!
	jOther := journal.NewSessionJournal("nm-wd-other-sid")
	jOther.State = journal.StateActiveGuest
	jOther.UserSID = "S-1-5-21-0-0-0-99999"
	if err := store.Save(&jOther); err != nil {
		t.Fatalf("Save other sid: %v", err)
	}
	if err := run([]string{"watchdog-takeover", "--data-root", dataRoot}, &out); !errors.Is(err, journal.ErrJournalOwnerMismatch) {
		t.Fatalf("watchdog-takeover(other SID) = %v, want ErrJournalOwnerMismatch", err)
	}

	// 2b. On Windows, missing/zero TS Session ID MUST also be rejected BEFORE any soft-exit/kill!
	if runtime.GOOS == "windows" {
		jZeroTS := journal.NewSessionJournal("nm-wd-zero-ts")
		jZeroTS.State = journal.StateActiveGuest
		jZeroTS.TSSessionID = 0
		if err := store.Save(&jZeroTS); err != nil {
			t.Fatalf("Save zero TS session: %v", err)
		}
		if err := run([]string{"watchdog-takeover", "--data-root", dataRoot}, &out); !errors.Is(err, journal.ErrJournalOwnerMismatch) {
			t.Fatalf("watchdog-takeover(zero TSSessionID) = %v, want ErrJournalOwnerMismatch", err)
		}
	}

	// 3. Clean VM dir index attr recovery via watchdog-takeover transitions WAL cleanly to completed.
	vmDir := filepath.Join(dataRoot, "vms", "vm-wd")
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	j.HostMutations.OneShotTokenID = ""
	j.HostMutations.OneShotPhase = journal.WALRestored
	j.HostMutations.IndexAttrs = []journal.IndexAttrEntry{
		{Path: vmDir, HadNotIndexed: false, Phase: journal.WALCommitted},
	}
	if err := store.Save(&j); err != nil {
		t.Fatalf("Save clean wd journal: %v", err)
	}
	out.Reset()
	if err := run([]string{"watchdog-takeover", "--data-root", dataRoot}, &out); err != nil {
		t.Fatalf("watchdog-takeover clean: %v", err)
	}
	reloaded, _, err := store.Load()
	if err != nil || reloaded.State != journal.StateCompleted || reloaded.HostMutations.IndexAttrs[0].Phase != journal.WALRestored {
		t.Fatalf("post watchdog-takeover journal = %+v, err=%v", reloaded, err)
	}
}
