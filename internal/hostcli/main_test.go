package hostcli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/nativemode/budget"
	"github.com/Nwflower/reims-go/internal/nativemode/cleanlogin"
	"github.com/Nwflower/reims-go/internal/nativemode/handoff"
	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/internal/nativemode/prociso"
	"github.com/Nwflower/reims-go/internal/nativemode/reclaim"
	"github.com/Nwflower/reims-go/internal/nativemode/reimsos"
)

// TestMain isolates the entire internal/hostcli test suite from the live
// user's HKCU RunOnce registry key by replacing defaultEnrollmentBackend with
// an in-memory mock unless overridden by an individual test.
func TestMain(m *testing.M) {
	defaultEnrollmentBackend = func() cleanlogin.EnrollmentBackend {
		return &mockCLIEnrollmentBackend{}
	}
	os.Exit(m.Run())
}

func TestBestEffortTuningSkipsRedundantWAL(t *testing.T) {
	root := t.TempDir()
	vmRoot := filepath.Join(root, "vms")
	dir := filepath.Join(vmRoot, "guest")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	h := cliHostOps{dataRoot: root, vmDir: dir}
	if _, err := budget.ApplyDirNotContentIndexed(vmRoot, dir); err != nil {
		t.Fatal(err)
	}
	j := journal.NewSessionJournal("tuning")
	// A zero Schema detects even an unsuccessful Save, which fills it first.
	assertNoSaves := func(wantEntries int) {
		t.Helper()
		j.Schema = 0
		for range 100 {
			if err := h.ApplyBestEffortTuning(t.Context(), 0, &j); err != nil {
				t.Fatal(err)
			}
		}
		if j.Schema != 0 || len(j.HostMutations.IndexAttrs) != wantEntries {
			t.Fatalf("unexpected Save or entry growth: schema=%d attrs=%+v", j.Schema, j.HostMutations.IndexAttrs)
		}
		j.Schema = journal.SchemaVersion
	}
	assertNoSaves(0)
	if runtime.GOOS != "windows" {
		return // Non-Windows platforms always report the attribute as present.
	}
	if err := budget.RestoreDirNotContentIndexed(vmRoot, dir, false); err != nil {
		t.Fatal(err)
	}
	if err := h.ApplyBestEffortTuning(t.Context(), 0, &j); err != nil {
		t.Fatal(err)
	}
	store := journal.NewStore(root)
	saved, ok, err := store.Load()
	if err != nil || !ok || len(saved.HostMutations.IndexAttrs) != 1 ||
		saved.HostMutations.IndexAttrs[0].Phase != journal.WALCommitted || saved.HostMutations.IndexAttrs[0].HadNotIndexed {
		t.Fatalf("missing committed original attribute: %+v, %v", saved, err)
	}
	// Clear the bit externally so only normalized-path deduplication can skip a write.
	if err := budget.RestoreDirNotContentIndexed(vmRoot, dir, false); err != nil {
		t.Fatal(err)
	}
	h.vmDir = filepath.Join(vmRoot, "GUEST") + string(os.PathSeparator)
	assertNoSaves(1)
	if j.HostMutations.IndexAttrs[0] != saved.HostMutations.IndexAttrs[0] {
		t.Fatal("restarts changed the original recovery record")
	}
	if err := h.RestoreReclaimedHost(t.Context(), &j, false); err != nil {
		t.Fatal(err)
	}
	h.vmDir = dir
	if err := h.ApplyBestEffortTuning(t.Context(), 0, &j); err != nil {
		t.Fatal(err)
	}
	if attrs := j.HostMutations.IndexAttrs; len(attrs) != 2 || attrs[0].Phase != journal.WALRestored || attrs[1].Phase != journal.WALCommitted {
		t.Fatalf("restored record prevented a new mutation: %+v", attrs)
	}
}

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
	if err := Run([]string{"recover", "--data-root", dataRoot}, &out); !errors.Is(err, journal.ErrSessionActive) {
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
	if err := Run([]string{"recover", "--data-root", dataRoot}, &out); !errors.Is(err, journal.ErrAgentStillAlive) {
		t.Fatalf("recover with live Agent = %v, want ErrAgentStillAlive", err)
	}
	j.Agent = journal.ProcessIdentity{}

	// 3. Pending OneShotTokenID (even with EMPTY phase!) MUST keep journal incomplete.
	j.HostMutations.OneShotTokenID = "one-shot-pending-token"
	j.HostMutations.OneShotPhase = ""
	if err := store.Save(&j); err != nil {
		t.Fatalf("Save pending one-shot: %v", err)
	}
	if err := Run([]string{"recover", "--data-root", dataRoot}, &out); err == nil {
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
	if err := Run([]string{"recover", "--data-root", dataRoot}, &out); !errors.Is(err, reclaim.ErrUnauthorizedRelaunch) {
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
	if err := Run([]string{"recover", "--data-root", dataRoot}, &out); !errors.Is(err, journal.ErrInvalidWALTransition) {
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
	if err := Run([]string{"tune-apply", "--data-root", dataRoot, "--vm-dir", vmDir}, &out); err != nil {
		t.Fatalf("tune-apply #1: %v", err)
	}
	out.Reset()
	if err := Run([]string{"tune-apply", "--data-root", dataRoot, "--vm-dir", vmDir}, &out); err != nil {
		t.Fatalf("tune-apply #2: %v", err)
	}
	reloaded, _, err = store.Load()
	if err != nil || len(reloaded.HostMutations.IndexAttrs) != 1 || reloaded.HostMutations.IndexAttrs[0].HadNotIndexed != origHad {
		t.Fatalf("repeated tune-apply mutated original WAL attr: %+v (want 1 entry had=%v)", reloaded.HostMutations.IndexAttrs, origHad)
	}
	out.Reset()
	if err := Run([]string{"recover", "--data-root", dataRoot}, &out); err != nil {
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
	if err := Run([]string{"tune-apply", "--data-root", dataRoot, "--vm-dir", vmDir}, &out); !errors.Is(err, journal.ErrInvalidWALTransition) {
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
	if err := Run([]string{"tune-apply", "--data-root", dataRoot, "--vm-dir", vmDir}, &out); err != nil {
		t.Fatalf("tune-apply on intent_pending: %v", err)
	}
	reloaded, _, err = store.Load()
	if err != nil || reloaded.HostMutations.IndexAttrs[0].Phase != journal.WALCommitted {
		t.Fatalf("after tune-apply(intent_pending) phase = %v, want committed (err=%v)", reloaded.HostMutations.IndexAttrs[0].Phase, err)
	}
	out.Reset()
	if err := Run([]string{"recover", "--data-root", dataRoot}, &out); err != nil {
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
	if err := Run([]string{"probe-budget", "--guest-ram-mib", "4096", "--graphics-pool-mib", "18446744073709551615"}, &out); err != nil {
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
	if err := Run([]string{"cgroup-check", "--self-scope", self, "--target-scope", "/user.slice/app.slice/x.scope/.."}, &out); err == nil {
		t.Fatal("expected traversal scope to be rejected")
	}
	if err := Run([]string{"cgroup-check", "--self-scope", self}, &out); err == nil {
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
	if err := Run([]string{"cgroup-check", "--self-scope", self, "--target-scope", "/" + scopeRel, "--cgroup-root", cgRoot, "--freeze"}, &out); err != nil {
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
	if err := Run([]string{"watchdog-takeover", "--data-root", dataRoot}, &out); err == nil {
		t.Fatal("watchdog-takeover must fail when OneShotTokenID cannot be revoked")
	}

	// 2. Mismatched SID journal MUST be rejected BEFORE takeover/termination!
	jOther := journal.NewSessionJournal("nm-wd-other-sid")
	jOther.State = journal.StateActiveGuest
	jOther.UserSID = "S-1-5-21-0-0-0-99999"
	if err := store.Save(&jOther); err != nil {
		t.Fatalf("Save other sid: %v", err)
	}
	if err := Run([]string{"watchdog-takeover", "--data-root", dataRoot}, &out); !errors.Is(err, journal.ErrJournalOwnerMismatch) {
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
		if err := Run([]string{"watchdog-takeover", "--data-root", dataRoot}, &out); !errors.Is(err, journal.ErrJournalOwnerMismatch) {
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
	if err := Run([]string{"watchdog-takeover", "--data-root", dataRoot}, &out); err != nil {
		t.Fatalf("watchdog-takeover clean: %v", err)
	}
	reloaded, _, err := store.Load()
	if err != nil || reloaded.State != journal.StateCompleted || reloaded.HostMutations.IndexAttrs[0].Phase != journal.WALRestored {
		t.Fatalf("post watchdog-takeover journal = %+v, err=%v", reloaded, err)
	}
}

func TestValidateCorpusAndRealVMMProbeCLI(t *testing.T) {
	corpusPath := filepath.Join("..", "..", "internal", "nativemode", "vmmadapter", "testdata", "v1_5_events.jsonl")
	var out bytes.Buffer
	if err := Run([]string{"validate-corpus", "--file", corpusPath}, &out); err != nil {
		t.Fatalf("validate-corpus: %v", err)
	}
	var res struct {
		Schema  string `json:"schema"`
		Entries int    `json:"entries"`
		Valid   bool   `json:"valid"`
	}
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatalf("unmarshal validate-corpus: %v", err)
	}
	if !res.Valid || res.Entries < 10 {
		t.Fatalf("unexpected validate-corpus output: %+v", res)
	}

	realFyRun := os.Getenv("REIMS_TEST_FYRUN_EXE")
	if _, err := os.Stat(realFyRun); realFyRun != "" && err == nil {
		out.Reset()
		if err := Run([]string{"probe-vmm", "--vmm-exe", realFyRun}, &out); err != nil {
			t.Fatalf("probe-vmm: %v", err)
		}
		if !bytes.Contains(out.Bytes(), []byte(`"native_fullscreen": true`)) {
			t.Fatalf("expected native_fullscreen=true on local fyrun.exe, got:\n%s", out.String())
		}
	}

	// P0-3: run without --handoff-proof MUST fail closed with ErrUnauthorizedLaunch!
	tmpCfg := filepath.Join(t.TempDir(), "fyrun.json")
	_ = os.WriteFile(tmpCfg, []byte(`{"schema":1,"name":"unauth"}`), 0o644)
	out.Reset()
	if err := Run([]string{"run", "--data-root", t.TempDir(), "--vmm-exe", "fyrun.exe", "--config", tmpCfg}, &out); !errors.Is(err, handoff.ErrUnauthorizedLaunch) {
		t.Fatalf("run without handoff proof = %v, want ErrUnauthorizedLaunch", err)
	}
	// Clean FyRun cutover: reject legacy --runtime=reims-vmm explicitly.
	out.Reset()
	if err := Run([]string{"run", "--runtime", "reims-vmm", "--data-root", t.TempDir(), "--vmm-exe", "fyrun.exe", "--config", tmpCfg}, &out); err == nil || !strings.Contains(err.Error(), "unsupported --runtime") {
		t.Fatalf("run with legacy --runtime=reims-vmm = %v, want unsupported --runtime error", err)
	}
}

func TestAgentSoftExitIPCTicketRoundTripAndCleanup(t *testing.T) {
	root := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ops := &cliHostOps{
		dataRoot:  root,
		cancelRun: cancel,
	}
	ops.watchdog.PID = uint32(os.Getpid())
	ops.watchdog.CreateTime100ns, _ = journal.ProcessCreateTime100ns(ops.watchdog.PID)
	if err := ops.armSoftExit(); err != nil {
		t.Fatalf("ArmWatchdogAndBroker: %v", err)
	}
	recPath := agentIPCFilePath(root)
	raw, err := os.ReadFile(recPath)
	if err != nil {
		ops.closeIPC()
		t.Fatalf("read persisted agent-ipc.json: %v", err)
	}
	var rec agentIPCRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		ops.closeIPC()
		t.Fatalf("unmarshal agent-ipc.json: %v", err)
	}
	if rec.Endpoint == "" || len(rec.Ticket) != 64 || rec.AgentPID != uint32(os.Getpid()) {
		ops.closeIPC()
		t.Fatalf("invalid agent-ipc record: %+v", rec)
	}

	// Watchdog dials using persisted endpoint+ticket and delivers real soft_exit!
	c, err := prociso.DialLocalIPC(rec.Endpoint, rec.Ticket)
	if err != nil {
		ops.closeIPC()
		t.Fatalf("DialLocalIPC(persisted ticket): %v", err)
	}
	if err := c.Call("soft_exit", nil, nil); err != nil {
		_ = c.Close()
		ops.closeIPC()
		t.Fatalf("Call(soft_exit): %v", err)
	}
	_ = c.Close()
	if ctx.Err() == nil {
		ops.closeIPC()
		t.Fatal("soft_exit RPC did not cancel run context")
	}

	// closeIPC MUST remove the persisted ticket file cleanly.
	ops.closeIPC()
	if _, err := os.Stat(recPath); !os.IsNotExist(err) {
		t.Fatalf("closeIPC left agent-ipc.json behind: %v", err)
	}
}

func TestPhase2CleanLoginRevocationFSEAndReimsOSPreflightCLI(t *testing.T) {
	mockBE := &mockCLIEnrollmentBackend{}
	origBE := defaultEnrollmentBackend
	defaultEnrollmentBackend = func() cleanlogin.EnrollmentBackend { return mockBE }
	t.Cleanup(func() { defaultEnrollmentBackend = origBE })

	// 1a. Real issued OneShotToken in WALCommitted -> recover transitions committed -> restore_pending -> restored!
	root := t.TempDir()
	tokStore := &cleanlogin.OneShotStore{DataRoot: root}
	rec, err := tokStore.Issue(10 * time.Minute)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	jStore := journal.NewStore(root)
	j := journal.NewSessionJournal("nm-oneshot-revoke")
	j.State = journal.StateActiveGuest
	j.HostMutations.OneShotTokenID = rec.TokenID
	j.HostMutations.OneShotPhase = journal.WALCommitted
	if err := jStore.Save(&j); err != nil {
		t.Fatalf("Save: %v", err)
	}
	var out bytes.Buffer
	if err := Run([]string{"recover", "--data-root", root}, &out); err != nil {
		t.Fatalf("recover valid one-shot token: %v", err)
	}
	reloaded, _, err := jStore.Load()
	if err != nil || reloaded.State != journal.StateCompleted || reloaded.HostMutations.OneShotPhase != journal.WALRestored {
		t.Fatalf("post-revoke journal = (%+v, %v), want completed + restored", reloaded, err)
	}
	if _, err := os.Stat(tokStore.Path()); !os.IsNotExist(err) {
		t.Fatalf("oneshot-token.json still exists after recover: %v", err)
	}

	// 1b. P1-1: WALIntentPending WITH an already-created token file MUST delete the token file!
	rootIntent := t.TempDir()
	tokStore2 := &cleanlogin.OneShotStore{DataRoot: rootIntent}
	rec2, err := tokStore2.Issue(10 * time.Minute)
	if err != nil {
		t.Fatalf("Issue(intent): %v", err)
	}
	jStore2 := journal.NewStore(rootIntent)
	j2 := journal.NewSessionJournal("nm-oneshot-intent-file")
	j2.State = journal.StateActiveGuest
	j2.HostMutations.OneShotTokenID = rec2.TokenID
	j2.HostMutations.OneShotPhase = journal.WALIntentPending
	if err := jStore2.Save(&j2); err != nil {
		t.Fatalf("Save(intent): %v", err)
	}
	out.Reset()
	if err := Run([]string{"recover", "--data-root", rootIntent}, &out); err != nil {
		t.Fatalf("recover intent_pending with existing token file: %v", err)
	}
	if _, err := os.Stat(tokStore2.Path()); !os.IsNotExist(err) {
		t.Fatalf("intent_pending recovery leaked existing oneshot-token.json: %v", err)
	}

	// 1c. WALRestorePending with already-deleted token file (crash after delete before commit) succeeds idempotently!
	rootRP := t.TempDir()
	jStore3 := journal.NewStore(rootRP)
	j3 := journal.NewSessionJournal("nm-oneshot-rp-missing")
	j3.State = journal.StateRestoreHost
	j3.HostMutations.OneShotTokenID = "already-deleted-token"
	j3.HostMutations.OneShotPhase = journal.WALRestorePending
	if err := jStore3.Save(&j3); err != nil {
		t.Fatalf("Save(rp): %v", err)
	}
	out.Reset()
	if err := Run([]string{"recover", "--data-root", rootRP}, &out); err != nil {
		t.Fatalf("recover restore_pending after file deletion: %v", err)
	}

	// 2. fse-probe returns honest 5-layer report (never supported on unpackaged test binary).
	out.Reset()
	if err := Run([]string{"fse-probe"}, &out); err != nil {
		t.Fatalf("fse-probe: %v", err)
	}
	if !bytes.Contains(out.Bytes(), []byte(`"safe_fallback"`)) || bytes.Contains(out.Bytes(), []byte(`"status": "supported"`)) {
		t.Fatalf("unexpected fse-probe output: %s", out.String())
	}

	// 3. P0-1: reimsos-preflight MUST reject default/empty invocation (no synthetic pass!).
	out.Reset()
	if err := Run([]string{"reimsos-preflight"}, &out); err == nil {
		t.Fatal("reimsos-preflight with no --disks/--snapshot must fail closed")
	}

	// 4. reimsos-mount-guard rejects missing snapshot & unknown tri-state evidence, passes complete evidence!
	if err := Run([]string{"reimsos-mount-guard"}, &out); err == nil {
		t.Fatal("reimsos-mount-guard without --snapshot must fail closed")
	}
	snapDir := t.TempDir()
	unknownMountSnap := filepath.Join(snapDir, "mount-unknown.json")
	_ = os.WriteFile(unknownMountSnap, []byte(`{"has_boot_current":true,"boot_current_id":0,"has_expected_boot_id":true,"expected_reimsos_boot_id":0,"handoff_volume_guid":"vol1","target_volume_guid":"vol1","handoff_nonce":2,"last_consumed_nonce":1}`), 0o600)
	if err := Run([]string{"reimsos-mount-guard", "--snapshot", unknownMountSnap}, &out); !errors.Is(err, reimsos.ErrEncryptedSystemDriveS4Guard) {
		t.Fatalf("mount-guard with unknown tri-state = %v, want ErrEncryptedSystemDriveS4Guard", err)
	}
	validMountSnap := filepath.Join(snapDir, "mount-valid.json")
	_ = os.WriteFile(validMountSnap, []byte(`{"has_boot_current":true,"boot_current_id":0,"has_expected_boot_id":true,"expected_reimsos_boot_id":0,"handoff_volume_guid":"vol1","target_volume_guid":"vol1","handoff_nonce":2,"last_consumed_nonce":1,"system_drive_encrypted":"false","hiberfil_active":"false","ntfs_dirty":"false","ntfs_logfile_clean":"true"}`), 0o600)
	out.Reset()
	if err := Run([]string{"reimsos-mount-guard", "--snapshot", validMountSnap}, &out); err != nil {
		t.Fatalf("mount-guard valid snapshot: %v", err)
	}
	if !bytes.Contains(out.Bytes(), []byte(`"rw_upgrade_allowed": true`)) {
		t.Fatalf("unexpected mount-guard output: %s", out.String())
	}
}

type mockCLIEnrollmentBackend struct {
	deleted []string
}

func (m *mockCLIEnrollmentBackend) RegisterOneShotStartup(string, string) error { return nil }
func (m *mockCLIEnrollmentBackend) DeleteOneShotStartup(name string) error {
	m.deleted = append(m.deleted, name)
	return nil
}
func (m *mockCLIEnrollmentBackend) TriggerUserSignOut(context.Context) error { return nil }

func TestPhase2BReclaimModeGuardConsumeOneShotAndQEMUArgsGuard(t *testing.T) {
	// Inject mock backend so tests NEVER touch live HKCU RunOnce!
	mockBE := &mockCLIEnrollmentBackend{}
	origBE := defaultEnrollmentBackend
	defaultEnrollmentBackend = func() cleanlogin.EnrollmentBackend { return mockBE }
	t.Cleanup(func() { defaultEnrollmentBackend = origBE })

	// 1. P0-1: tier-a without an independent RM Broker MUST fail closed!
	root := t.TempDir()
	j := journal.NewSessionJournal("nm-2b-reclaim")
	h := &cliHostOps{
		dataRoot:       root,
		reclaimMode:    "tier-a",
		reclaimTargets: []reclaim.TargetApp{{PID: 12345, ImagePath: `C:\fake.exe`}},
	}
	if err := h.ReclaimHost(context.Background(), &j); err == nil || !strings.Contains(err.Error(), "RM Broker") {
		t.Fatalf("ReclaimHost(tier-a without broker) = %v, want RM Broker error", err)
	}
	// auto / tier-b without authorized manifest MUST also fail closed.
	h.reclaimMode = "auto"
	if err := h.ReclaimHost(context.Background(), &j); !errors.Is(err, reclaim.ErrUnauthorizedRelaunch) {
		t.Fatalf("ReclaimHost(auto without manifest) = %v, want ErrUnauthorizedRelaunch", err)
	}

	// 2. consume-oneshot CLI roundtrip + WAL closure + replay rejection (zero live registry side effects!).
	tokStore := &cleanlogin.OneShotStore{DataRoot: root}
	rec, err := tokStore.Issue(10 * time.Minute)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	jStore := journal.NewStore(root)
	jConsume := journal.NewSessionJournal("nm-2b-consume")
	jConsume.State = journal.StateActiveGuest
	jConsume.HostMutations.OneShotTokenID = rec.TokenID
	jConsume.HostMutations.OneShotEntryName = "CustomCLIEntry"
	jConsume.HostMutations.OneShotPhase = journal.WALCommitted
	if err := jStore.Save(&jConsume); err != nil {
		t.Fatalf("Save(consume): %v", err)
	}
	var out bytes.Buffer
	if err := Run([]string{"consume-oneshot", "--data-root", root, "--token", rec.TokenID, "--entry-name", "CustomCLIEntry"}, &out); err != nil {
		t.Fatalf("consume-oneshot: %v", err)
	}
	if !bytes.Contains(out.Bytes(), []byte(`"consumed": true`)) {
		t.Fatalf("unexpected consume-oneshot output: %s", out.String())
	}
	loaded, exists, err := jStore.Load()
	if err != nil || !exists || loaded.HostMutations.OneShotPhase != journal.WALRestored {
		t.Fatalf("journal after consume-oneshot = (%q, exists=%v, %v), want restored", loaded.HostMutations.OneShotPhase, exists, err)
	}
	if len(mockBE.deleted) == 0 || mockBE.deleted[0] != "CustomCLIEntry" {
		t.Fatalf("expected CustomCLIEntry delete, got %v", mockBE.deleted)
	}
	if err := Run([]string{"consume-oneshot", "--data-root", root, "--token", rec.TokenID, "--entry-name", "CustomCLIEntry"}, &out); err == nil {
		t.Fatal("replayed consume-oneshot must fail closed")
	}

	// 2b. P1-2: recover uses persisted custom OneShotEntryName!
	rootRec := t.TempDir()
	recTokStore := &cleanlogin.OneShotStore{DataRoot: rootRec}
	recTok, err := recTokStore.Issue(10 * time.Minute)
	if err != nil {
		t.Fatalf("Issue(recover custom): %v", err)
	}
	recJStore := journal.NewStore(rootRec)
	jCustomRec := journal.NewSessionJournal("nm-2b-custom-recover")
	jCustomRec.State = journal.StateActiveGuest
	jCustomRec.HostMutations.OneShotTokenID = recTok.TokenID
	jCustomRec.HostMutations.OneShotEntryName = "RecoveredCustomRunOnce"
	jCustomRec.HostMutations.OneShotPhase = journal.WALCommitted
	if err := recJStore.Save(&jCustomRec); err != nil {
		t.Fatalf("Save(custom recover): %v", err)
	}
	mockBE.deleted = nil
	out.Reset()
	if err := Run([]string{"recover", "--data-root", rootRec}, &out); err != nil {
		t.Fatalf("recover custom OneShotEntryName: %v", err)
	}
	if len(mockBE.deleted) != 1 || mockBE.deleted[0] != "RecoveredCustomRunOnce" {
		t.Fatalf("recover deleted %v, want [RecoveredCustomRunOnce]", mockBE.deleted)
	}

	// 3. P0-2: cmdRun --runtime=qemu rejects missing/empty --qemu-args-json.
	ct, _ := journal.ProcessCreateTime100ns(uint32(os.Getpid()))
	if ct == 0 {
		ct = 1
	}
	proofPath, _, err := handoff.WriteHandoffProof(root, uint32(os.Getpid()), ct, 30*time.Second)
	if err != nil {
		t.Fatalf("WriteHandoffProof: %v", err)
	}
	if err := Run([]string{"run", "--runtime", "qemu", "--data-root", root, "--handoff-proof", proofPath, "--vmm-exe", "qemu-system-x86_64", "--qmp-addr", "127.0.0.1:4444"}, &out); err == nil || !strings.Contains(err.Error(), "--qemu-args-json") {
		t.Fatalf("run --runtime=qemu without --qemu-args-json = %v", err)
	}
	emptyArgsFile := filepath.Join(root, "empty-qemu-args.json")
	_ = os.WriteFile(emptyArgsFile, []byte(`[]`), 0o600)
	proofPath2, _, err := handoff.WriteHandoffProof(root, uint32(os.Getpid()), ct, 30*time.Second)
	if err != nil {
		t.Fatalf("WriteHandoffProof 2: %v", err)
	}
	if err := Run([]string{"run", "--runtime", "qemu", "--data-root", root, "--handoff-proof", proofPath2, "--vmm-exe", "qemu-system-x86_64", "--qmp-addr", "127.0.0.1:4444", "--qemu-args-json", emptyArgsFile}, &out); err == nil || !strings.Contains(err.Error(), "non-empty VM arguments") {
		t.Fatalf("run --runtime=qemu with empty --qemu-args-json = %v", err)
	}

	// 4. Cross-module integration: linux-probe runs read-only and WailsLauncher rejects non-Wails exe.
	out.Reset()
	if err := Run([]string{"linux-probe"}, &out); err != nil {
		t.Fatalf("linux-probe: %v", err)
	}
	if !bytes.Contains(out.Bytes(), []byte(`"read_only": true`)) {
		t.Fatalf("unexpected linux-probe output: %s", out.String())
	}
	hWails := &cliHostOps{wailsExe: filepath.Join(root, "not-reims.exe"), wailsSHA256: strings.Repeat("a", 64)}
	if err := hWails.RelaunchWails(context.Background()); !errors.Is(err, reclaim.ErrUnauthorizedRelaunch) {
		t.Fatalf("RelaunchWails(non-reims-go.exe) = %v, want ErrUnauthorizedRelaunch", err)
	}
}

func TestWaitIdentityExitKernelWait(t *testing.T) {
	if err := waitIdentityExit(context.Background(), 0, 0, time.Second, "unused"); err != nil {
		t.Fatalf("pid=0 should return nil, got %v", err)
	}
	if err := waitIdentityExit(context.Background(), uint32(os.Getpid()), -1, time.Second, "unused"); err == nil {
		t.Fatal("negative createTime100ns must fail")
	}
	if err := waitIdentityExit(context.Background(), uint32(os.Getpid()), 0, time.Second, "unused"); err == nil {
		t.Fatal("zero createTime100ns with non-zero pid must fail")
	}
	selfPID := uint32(os.Getpid())
	selfCT, ok := journal.ProcessCreateTime100ns(selfPID)
	if !ok {
		t.Skip("platform does not expose process create time")
	}
	// Live self process times out with custom timeoutMsg (not context.DeadlineExceeded).
	err := waitIdentityExit(context.Background(), selfPID, selfCT, 25*time.Millisecond, "custom still alive")
	if err == nil || err.Error() != "custom still alive" {
		t.Fatalf("live process timeout = %v, want custom still alive", err)
	}
	// Parent cancellation propagates context.Canceled.
	parentCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := waitIdentityExit(parentCtx, selfPID, selfCT, time.Second, "custom still alive"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled parent = %v, want context.Canceled", err)
	}
	// Mismatched create time immediately treats original process as exited.
	start := time.Now()
	if err := waitIdentityExit(context.Background(), selfPID, selfCT+1, time.Second, "custom still alive"); err != nil {
		t.Fatalf("mismatched createTime = %v, want nil", err)
	}
	if elapsed := time.Since(start); elapsed > 250*time.Millisecond {
		t.Fatalf("mismatched createTime wait took %s, expected immediate kernel check", elapsed)
	}
}
