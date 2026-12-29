package hostcli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/internal/nativemode/prociso"
	"github.com/Nwflower/reims-go/internal/nativemode/reclaim"
	"github.com/Nwflower/reims-go/internal/nativemode/supervisor"
)

func spawnCLIChild(exe string, args []string, dir string) (*prociso.ManagedProcess, error) {
	return prociso.SpawnDetachedIndependent(exe, append([]string{"-test.run=^TestDetachedCLIChild$", "--"}, args...), dir)
}

// Use the same TestMain isolation in every process. Simulate an unexpected
// supervisor exit with its lock held, after both helpers have authenticated.
func TestDetachedCLIChild(t *testing.T) {
	i := slices.Index(os.Args, "--")
	if i < 0 || i+1 >= len(os.Args) {
		return
	}
	args := os.Args[i+1:]
	if args[0] == "guest" {
		time.Sleep(time.Minute)
		return
	}
	if args[0] == "delayed-broker-exit" {
		time.Sleep(500 * time.Millisecond)
		return
	}
	if args[0] != "mock-supervisor" {
		if err := Run(args, io.Discard); err != nil {
			t.Fatal(err)
		}
		return
	}
	hang := args[2] == "hang"
	j := journal.NewSessionJournal("")
	var hung atomic.Bool
	h := &cliHostOps{
		dataRoot: args[1], reclaimMode: "tier-a",
		spawn: func(exe string, argv []string, dir string) (*prociso.ManagedProcess, error) {
			if hang && argv[0] == "watchdog-daemon" {
				argv = append(argv, "--heartbeat-interval", "50ms", "--hang-timeout", "500ms")
			}
			return spawnCLIChild(exe, argv, dir)
		},
		heartbeat: func() supervisor.Heartbeat {
			return supervisor.Heartbeat{Phase: journal.StateWailsDetached, BindingSession: j.SessionID}
		},
		probeOverlay: func() bool { return !hung.Load() },
		cancelRun: func() {
			if err := os.WriteFile(filepath.Join(args[1], "soft-exit"), nil, 0600); err != nil {
				panic(err)
			}
		},
	}
	if err := h.ArmWatchdogAndBroker(t.Context()); err != nil {
		t.Fatal(err)
	}
	store := journal.NewStore(h.dataRoot)
	lock, err := store.TryAcquireSessionLock()
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	if err := j.SetCurrentAgentIdentity(); err != nil {
		t.Fatal(err)
	}
	j.Watchdog, j.RMBroker = h.HelperIdentities()
	j.RMBrokerEndpoint = h.BrokerEndpoint()
	ids, err := json.Marshal([]journal.ProcessIdentity{j.Watchdog, j.RMBroker})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.dataRoot, "helpers.json"), ids, 0600); err != nil {
		t.Fatal(err)
	}
	j.State = journal.StateWailsDetached
	if err := store.Save(&j); err != nil {
		t.Fatal(err)
	}
	if err := h.DetachWailsAndWaitExit(t.Context()); err != nil {
		t.Fatal(err)
	}
	j.State = journal.StateActiveGuest
	j.Reclaim.Tier = reclaim.TierARM
	j.HostMutations.OneShotPhase = journal.WALIntentPending
	if err := store.Save(&j); err != nil {
		t.Fatal(err)
	}
	if hang {
		hung.Store(true)
		rec, err := store.TryAcquireRecoveryLock()
		if err != nil {
			t.Fatal(err)
		}
		defer rec.Release()
		time.Sleep(30 * time.Second)
		t.Fatal("hung agent never terminated")
	}
	os.Exit(17)
}

func TestDetachedWatchdogAndBrokerSurviveSupervisor(t *testing.T) {
	for _, fault := range []string{"crash", "hang"} {
		t.Run(fault, func(t *testing.T) { testDetachedRecovery(t, fault) })
	}
}

func testDetachedRecovery(t *testing.T, fault string) {
	root := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	proc, err := spawnCLIChild(exe, []string{"mock-supervisor", root, fault}, "")
	if errors.Is(err, prociso.ErrBreakawayDenied) {
		t.Skip("outer job forbids independent child")
	}
	if err != nil {
		t.Fatal(err)
	}
	defer proc.Close()
	if exited, err := proc.Wait(12 * time.Second); err != nil || !exited {
		_ = proc.TerminateAndWait(time.Second)
		t.Fatal("mock supervisor failed to exit", err)
	}
	start := time.Now()
	if fault == "hang" {
		if _, err := os.Stat(filepath.Join(root, "soft-exit")); err != nil {
			t.Fatal("missing authenticated soft-exit before forced takeover", err)
		}
	}
	// Polling the WAL itself races Windows' exclusive atomic replacement.
	data, err := os.ReadFile(filepath.Join(root, "helpers.json"))
	var ids []journal.ProcessIdentity
	if err != nil || json.Unmarshal(data, &ids) != nil || len(ids) != 2 {
		t.Fatal("missing helper identities", err)
	}
	for _, id := range ids {
		if id.PID == 0 || id.CreateTime100ns <= 0 {
			t.Fatal("missing helper identity")
		}
		if err := waitIdentityExit(t.Context(), id.PID, id.CreateTime100ns, 6*time.Second, "orphaned helper"); err != nil {
			t.Fatal(err)
		}
	}
	j, ok, err := journal.NewStore(root).Load()
	if err != nil || !ok || j.NeedsRecovery() || j.Agent.PID != proc.PID || j.State != journal.StateCompleted || j.RecoveryOwner != "watchdog" || j.BrokerLost || j.HostMutations.OneShotPhase != journal.WALRestored {
		t.Fatalf("bad recovery: %+v %v", j, err)
	}
	t.Logf("completed WAL and helper exits observed %s after process exit", time.Since(start))
}

func TestIndependentRecoveryFencesBrokerAndDeduplicates(t *testing.T) {
	for _, entry := range []string{"recover", "watchdog-takeover"} {
		t.Run(entry, func(t *testing.T) {
			root := t.TempDir()
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			job, err := prociso.NewRuntimeJob()
			if err != nil {
				t.Fatal(err)
			}
			defer job.Close()
			proc, err := prociso.SpawnInRuntimeJob(job, exe, []string{"-test.run=^TestDetachedCLIChild$", "--", "delayed-broker-exit"}, "", true)
			if err != nil {
				t.Fatal(err)
			}
			defer proc.Close()
			j := journal.NewSessionJournal("")
			j.RMBroker.PID = proc.PID
			j.RMBroker.CreateTime100ns, _ = journal.ProcessCreateTime100ns(proc.PID)
			j.RMBrokerEndpoint = "expired-session-endpoint"
			self := uint32(os.Getpid())
			ct, _ := journal.ProcessCreateTime100ns(self)
			j.Reclaim = journal.ReclaimSection{Tier: reclaim.TierARM, Apps: []journal.AppReclaimEntry{{
				PID: self, CreateTime100ns: ct, ImagePath: exe, Phase: journal.WALCommitted, CloseRequestedAtUnixNano: time.Now().Add(-time.Minute).UnixNano(),
			}}}
			store := journal.NewStore(root)
			if err := store.Save(&j); err != nil {
				t.Fatal(err)
			}
			if !prociso.MatchesProcess(proc.PID, j.RMBroker) {
				t.Fatal("expected active broker")
			}
			if err := Run([]string{entry, "--data-root", root}, io.Discard); err != nil {
				t.Fatal(err)
			}
			if prociso.MatchesProcess(proc.PID, j.RMBroker) {
				t.Fatal("raced live broker")
			}
			if err := Run([]string{"recover", "--data-root", root}, io.Discard); err != nil {
				t.Fatal(err)
			}
			got, ok, err := store.Load()
			if err != nil || !ok || !got.BrokerLost || got.NeedsRecovery() || got.Reclaim.Apps[0].RestoredPID != self {
				t.Fatal(got, err)
			}
		})
	}
}

func TestHandoffRejectsDeadWatchdog(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	job, err := prociso.NewRuntimeJob()
	if err != nil {
		t.Fatal(err)
	}
	defer job.Close()
	child, err := prociso.SpawnInRuntimeJob(job, exe, []string{"-test.run=^TestDetachedCLIChild$"}, "", true)
	if err != nil {
		t.Fatal(err)
	}
	defer child.Close()
	id := journal.ProcessIdentity{PID: child.PID}
	id.CreateTime100ns, _ = journal.ProcessCreateTime100ns(id.PID)
	if exited, err := child.Wait(10 * time.Second); err != nil || !exited || id.CreateTime100ns <= 0 {
		t.Fatal(id, err)
	}
	h := &cliHostOps{watchdog: id, watchdogProcess: child}
	if err := h.DetachWailsAndWaitExit(t.Context()); err == nil {
		t.Fatal("accepted handoff without watchdog")
	}
}

func TestHelpersFailClosed(t *testing.T) {
	h := &cliHostOps{dataRoot: t.TempDir(), spawn: func(string, []string, string) (*prociso.ManagedProcess, error) {
		return nil, prociso.ErrBreakawayDenied
	}}
	defer h.closeIPC()
	if err := h.ArmWatchdogAndBroker(context.Background()); !errors.Is(err, prociso.ErrBreakawayDenied) {
		t.Fatal(err)
	}
}

func TestHealthySupervisorChild(t *testing.T) {
	root := os.Getenv("REIMS_TEST_HEALTHY_SUPERVISOR")
	if root == "" {
		return
	}
	job, err := prociso.NewRuntimeJob()
	if err != nil {
		t.Fatal(err)
	}
	defer job.Close()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	guest, err := prociso.SpawnInRuntimeJob(job, exe, []string{"-test.run=^TestDetachedCLIChild$", "--", "guest"}, "", true)
	if err != nil {
		t.Fatal(err)
	}
	defer guest.Close()
	store := journal.NewStore(root)
	lock, err := store.TryAcquireSessionLock()
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	j := journal.NewSessionJournal("")
	if err := j.SetCurrentAgentIdentity(); err != nil {
		t.Fatal(err)
	}
	j.State = journal.StateActiveGuest
	j.VM.VMMPID = guest.PID
	j.VM.CreateTime100ns, _ = journal.ProcessCreateTime100ns(guest.PID)
	h := &cliHostOps{dataRoot: root, cancelRun: func() { os.Exit(19) }}
	if err := h.armSoftExit(); err != nil {
		t.Fatal(err)
	}
	defer h.closeIPC()
	if err := store.Save(&j); err != nil {
		t.Fatal(err)
	}
	if err := json.NewEncoder(os.Stdout).Encode(j); err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
}

func TestUnboundTakeoverCannotKillHealthySupervisor(t *testing.T) {
	root := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestHealthySupervisorChild$")
	cmd.Env = append(os.Environ(), "REIMS_TEST_HEALTHY_SUPERVISOR="+root)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = in.Close()
		if err := cmd.Wait(); err != nil {
			t.Error("supervisor did not exit normally", err)
		}
	}()
	var j journal.SessionJournal
	if err := json.NewDecoder(out).Decode(&j); err != nil || j.Agent.PID != uint32(cmd.Process.Pid) {
		t.Fatal("invalid supervisor", err)
	}
	guest := journal.ProcessIdentity{PID: j.VM.VMMPID, CreateTime100ns: j.VM.CreateTime100ns}
	for _, extra := range [][]string{nil, {"--agent-pipe", "wrong", "--agent-ticket", "wrong"}, nil} {
		args := append([]string{"watchdog-takeover", "--data-root", root}, extra...)
		err := Run(args, io.Discard)
		if !errors.Is(err, prociso.ErrIPCUnauthorized) {
			t.Fatalf("expected explicit refusal, got %v", err)
		}
		if !prociso.MatchesProcess(j.Agent.PID, j.Agent) || !prociso.MatchesProcess(guest.PID, guest) {
			t.Fatal("unauthorized takeover stopped supervisor or guest")
		}
		t.Log(err)
	}
	// Simulate transient/unreachable IPC endpoint while supervisor is alive:
	// standalone watchdog-takeover must still refuse instead of escalating to force-kill.
	deadRec, err := json.Marshal(agentIPCRecord{
		Endpoint:             "nonexistent-pipe-" + journal.GenerateSessionID(),
		Ticket:               "stale-ticket",
		AgentPID:             j.Agent.PID,
		AgentCreateTime100ns: j.Agent.CreateTime100ns,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agentIPCFilePath(root), deadRec, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Run([]string{"watchdog-takeover", "--data-root", root}, io.Discard); !errors.Is(err, prociso.ErrIPCUnauthorized) {
		t.Fatalf("unreachable IPC escalated to termination: %v", err)
	}
	if !prociso.MatchesProcess(j.Agent.PID, j.Agent) || !prociso.MatchesProcess(guest.PID, guest) {
		t.Fatal("communication failure during unbound takeover stopped supervisor or guest")
	}
}

func TestSoftExitRPCRefusalStopsTakeover(t *testing.T) {
	// Older peers may accept the handshake and reject the method itself.
	tickets := journal.NewTicketStore(30 * time.Second)
	srv, err := prociso.NewLocalIPCServer("deny-"+journal.GenerateSessionID(), tickets, func(_ prociso.PeerIdentity, req prociso.IPCRequest) prociso.IPCResponse {
		return prociso.IPCResponse{Error: "unbound caller for " + req.Method}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	id := journal.ProcessIdentity{PID: uint32(os.Getpid())}
	id.CreateTime100ns, _ = journal.ProcessCreateTime100ns(id.PID)
	token, err := tickets.Issue()
	if err != nil {
		t.Fatal(err)
	}
	rec := agentIPCRecord{Endpoint: srv.Endpoint(), Ticket: token, AgentPID: id.PID, AgentCreateTime100ns: id.CreateTime100ns}
	forced := false
	wd := supervisor.Watchdog{Store: journal.NewStore(t.TempDir()), Ops: supervisor.WatchdogOps{
		SendSoftExit:       func(ctx context.Context) (bool, error) { return false, requestSoftExit(ctx, rec, id) },
		TerminateAgentWait: func(context.Context, time.Duration) error { forced = true; return nil },
	}}
	if err := wd.TakeoverHungAgent(t.Context()); !errors.Is(err, prociso.ErrIPCUnauthorized) || forced {
		t.Fatal("RPC refusal escalated to termination", err, forced)
	}
}

func TestWatchdogCannotArmBeforeOverlayResponds(t *testing.T) {
	h := &cliHostOps{
		dataRoot: t.TempDir(), spawn: spawnCLIChild,
		heartbeat:    func() supervisor.Heartbeat { return supervisor.Heartbeat{Phase: journal.StateBrokerArmed} },
		probeOverlay: func() bool { return false },
	}
	defer h.closeIPC()
	err := h.ArmWatchdogAndBroker(t.Context())
	if errors.Is(err, prociso.ErrBreakawayDenied) {
		t.Skip("outer job forbids independent child")
	}
	if err == nil || h.watchdog.PID != 0 || h.watchdogProcess != nil {
		t.Fatal("watchdog reported ready without a responsive overlay", err)
	}
}
