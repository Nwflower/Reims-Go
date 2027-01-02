package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/internal/nativemode/prociso"
)

type crashBeforeReady struct {
	fakeRuntime
	t     *testing.T
	store *journal.Store
	id    journal.ProcessIdentity
}

func (r *crashBeforeReady) Launch(_ context.Context, req LaunchRequest) (RuntimeLaunchInfo, error) {
	old, ok, err := r.store.Load()
	if err != nil || !ok || old.VM.VMMPID != 0 || old.VM.CreateTime100ns != 0 || old.VM.SessionGen != 0 {
		r.t.Fatal("stale previous generation", old, err)
	}
	if err := req.OnSpawned(r.id.PID, r.id.CreateTime100ns); err != nil {
		r.t.Fatal(err)
	}
	os.Exit(23) // No ready handshake, exit callback or deferred cleanup.
	return RuntimeLaunchInfo{}, nil
}

func TestBeforeReadyChild(t *testing.T) {
	root := os.Getenv("REIMS_PRE_READY_ROOT")
	if root == "" {
		return
	}
	r := &crashBeforeReady{t: t, store: journal.NewStore(root)}
	if err := json.Unmarshal([]byte(os.Getenv("REIMS_PRE_READY_VMM")), &r.id); err != nil {
		t.Fatal(err)
	}
	s := New(Config{Store: r.store, Host: &fakeHost{}, Runtime: r})
	s.journal = journal.NewSessionJournal("")
	if err := s.journal.SetCurrentAgentIdentity(); err != nil {
		t.Fatal(err)
	}
	s.journal.VM = journal.VMRecord{SessionGen: 1, VMMPID: 123, CreateTime100ns: 456}
	if err := r.store.Save(&s.journal); err != nil {
		t.Fatal(err)
	}
	_, err := s.runRuntimeCycle(t.Context())
	t.Fatal("unexpected return before crash", err)
}

func TestCrashBetweenSpawnAndReady(t *testing.T) {
	root := t.TempDir()
	vmm := monitorProcess(t)
	encoded, _ := json.Marshal(vmm)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.Command(exe, "-test.run=^TestBeforeReadyChild$")
	child.Env = append(os.Environ(), "REIMS_PRE_READY_ROOT="+root, "REIMS_PRE_READY_VMM="+string(encoded))
	if out, err := child.CombinedOutput(); err == nil || child.ProcessState.ExitCode() != 23 {
		t.Fatalf("child %s: %v", out, err)
	}
	store := journal.NewStore(root)
	j, ok, err := store.Load()
	if err != nil || !ok || j.VM.VMMPID != vmm.PID || j.VM.CreateTime100ns != vmm.CreateTime100ns {
		t.Fatal(j, err)
	}
	var waited, restored bool
	wd := Watchdog{Store: store, Ops: WatchdogOps{
		WaitVMMExit: func(ctx context.Context, pid uint32, ct int64, timeout time.Duration) error {
			if !prociso.MatchesProcess(pid, vmm) || ct != vmm.CreateTime100ns {
				return errors.New("incorrect live VMM")
			}
			if err := prociso.TerminateProcessByIdentity(pid, ct, timeout); err != nil {
				return err
			}
			if err := prociso.WaitProcessExit(ctx, pid, uint64(ct)); err != nil {
				return err
			}
			waited = true
			return nil
		},
		RestoreDesktopFirst: func(bool) error { restored = waited; return nil },
	}}
	if err := wd.Run(t.Context(), Monitor{Agent: j.Agent, Ping: func(context.Context) (Heartbeat, error) { return Heartbeat{}, nil }}); err != nil || !restored {
		t.Fatal("restore before VMM exit", err)
	}
}

func TestBrokerLossSaveFailureKeepsGuestSupervised(t *testing.T) {
	t.Run("transient", func(t *testing.T) { testBrokerLossSaveFailure(t, false) })
	t.Run("persistent", func(t *testing.T) { testBrokerLossSaveFailure(t, true) })
}

func testBrokerLossSaveFailure(t *testing.T, persistent bool) {
	store := journal.NewStore(t.TempDir())
	host, rt := &fakeHost{}, &fakeRuntime{}
	events := make(chan PromptEvent)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	s := New(Config{Store: store, Runtime: rt, Host: host, Events: events})
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	send := func(kind string) {
		select {
		case events <- PromptEvent{Kind: kind, SessionGen: 1}:
		case err := <-done:
			t.Fatalf("supervision ended before %s: %v", kind, err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	send("barrier")
	if s.State() != journal.StateActiveGuest {
		t.Fatal(s.State())
	}
	path := store.JournalPath()
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	send("broker_lost")
	send("barrier")
	if s.State() != journal.StateActiveGuest {
		t.Fatal(s.State())
	}
	if persistent {
		for _, kind := range []string{"hotkey", "control_disconnected"} {
			send(kind)
			send("barrier")
			if s.State() != journal.StateExitPrompt {
				t.Fatal("lost exit prompt after", kind, s.History())
			}
			if err := store.CheckPreflightClean(); !errors.Is(err, journal.ErrSessionActive) {
				t.Fatal("lost supervision lock", err)
			}
		}
	} else {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path+".old", path); err != nil {
			t.Fatal(err)
		}
	}
	send("vmm_exited")
	err := <-done
	if err == nil || !strings.Contains(err.Error(), "persist broker loss") || !rt.stopped || !s.vmmConfirmedExited || rt.forceCalls != 0 || rt.acpiCalls != 0 {
		t.Fatalf("unsafe exit %v %+v %+v", err, rt, host)
	}
	if persistent {
		if !s.controlLost || !s.journal.BrokerLost || s.State() == journal.StateCompleted {
			t.Fatal("lost in-memory state or claimed recovery without a writable WAL", s.History())
		}
	} else if !host.lastBypassRM || s.State() != journal.StateCompleted {
		t.Fatal("missing recovery", s.History())
	}
}

type failedDesktop struct{ fakeHost }

var desktopFailure = errors.New("failed desktop pin")

func (*failedDesktop) RelaunchWails(context.Context) error { return desktopFailure }

func TestRelaunchFailureStillCompletesRecovery(t *testing.T) {
	store := journal.NewStore(t.TempDir())
	host := &failedDesktop{}
	events := make(chan PromptEvent, 1)
	events <- PromptEvent{Kind: "vmm_exited", SessionGen: 1}
	s := New(Config{Store: store, Runtime: &fakeRuntime{}, Host: host, Events: events})
	if err := s.Run(t.Context()); !errors.Is(err, desktopFailure) || !host.desktopRestored || s.State() != journal.StateCompleted {
		t.Fatal(err, s.State())
	}
	j := journal.NewSessionJournal("")
	if err := store.Save(&j); err != nil {
		t.Fatal(err)
	}
	w := Watchdog{Store: store, Ops: WatchdogOps{SendSoftExit: func(context.Context) (bool, error) { return true, nil }, RelaunchWails: host.RelaunchWails}}
	if err := w.TakeoverHungAgent(t.Context()); !errors.Is(err, desktopFailure) {
		t.Fatal(err)
	}
	if disk, ok, err := store.Load(); err != nil || !ok || disk.State != journal.StateCompleted {
		t.Fatal(disk, err)
	}
}

func TestAdmissionWaitsForCurrentWAL(t *testing.T) {
	store := journal.NewStore(t.TempDir())
	old := journal.NewSessionJournal("")
	old.State = journal.StateCompleted
	if err := store.Save(&old); err != nil {
		t.Fatal(err)
	}
	id := monitorProcess(t)
	w := Watchdog{Store: store}
	ready := false
	start := time.Now()
	err := w.Run(t.Context(), Monitor{Agent: id, Interval: 5 * time.Millisecond, HangTimeout: 20 * time.Millisecond, AdmissionTimeout: 125 * time.Millisecond, Ready: func() error { ready = true; return nil }, Ping: func(context.Context) (Heartbeat, error) { return Heartbeat{OverlayResponsive: true}, nil }})
	if err == nil || !ready || time.Since(start) < 100*time.Millisecond || !prociso.MatchesProcess(id.PID, id) {
		t.Fatal("missing WAL bypassed deadline or killed live agent", err)
	}
}

func TestWatchdogRejectsFailedFirstHeartbeat(t *testing.T) {
	id := monitorProcess(t)
	for _, fault := range []string{"ipc", "overlay", "blocked"} {
		t.Run(fault, func(t *testing.T) {
			w := Watchdog{Store: journal.NewStore(t.TempDir())}
			ready := false
			err := w.Run(t.Context(), Monitor{
				Agent: id, Interval: 5 * time.Millisecond, HangTimeout: 100 * time.Millisecond,
				Ready: func() error { ready = true; return nil },
				Ping: func(ctx context.Context) (Heartbeat, error) {
					switch fault {
					case "ipc":
						return Heartbeat{}, errors.New("pipe unavailable")
					case "blocked":
						<-ctx.Done()
						return Heartbeat{}, ctx.Err()
					default:
						return Heartbeat{OverlayResponsive: false}, nil
					}
				},
			})
			if err == nil || ready || !prociso.MatchesProcess(id.PID, id) {
				t.Fatal("failed first probe admitted or killed supervisor", err)
			}
		})
	}
}

func TestBoundWatchdogOutlivesAdmissionWithUnreadableWAL(t *testing.T) {
	store := journal.NewStore(t.TempDir())
	j := journal.NewSessionJournal("")
	j.Agent = monitorProcess(t)
	j.State = journal.StateWailsDetached
	if err := store.Save(&j); err != nil {
		t.Fatal(err)
	}
	w := Watchdog{Store: store}
	bound := make(chan struct{})
	done := make(chan error, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	go func() {
		done <- w.Run(ctx, Monitor{
			Agent: j.Agent, Interval: 10 * time.Millisecond, HangTimeout: time.Second,
			AdmissionTimeout: 300 * time.Millisecond,
			Ready:            func() error { return nil },
			Ping: func(context.Context) (Heartbeat, error) {
				return Heartbeat{Phase: journal.StateWailsDetached, BindingSession: j.SessionID, OverlayResponsive: true}, nil
			},
			Bound: func(_ context.Context, disk *journal.SessionJournal) error {
				if disk.SessionID != j.SessionID {
					return errors.New("wrong session")
				}
				close(bound)
				return nil
			},
		})
	}()
	select {
	case <-bound:
	case err := <-done:
		t.Fatal("no binding receipt", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	path := store.JournalPath()
	if err := os.Rename(path, path+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		t.Fatal("lost bound watchdog on transient WAL read failure", err)
	case <-time.After(450 * time.Millisecond):
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".saved", path); err != nil {
		t.Fatal(err)
	}
	if err := prociso.TerminateProcessByIdentity(j.Agent.PID, j.Agent.CreateTime100ns, time.Second); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if disk, ok, err := store.Load(); err != nil || !ok || disk.State != journal.StateCompleted || disk.RecoveryOwner != "watchdog" {
		t.Fatal("lost supervision", disk, err)
	}
}
