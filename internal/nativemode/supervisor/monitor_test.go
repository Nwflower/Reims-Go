package supervisor

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/internal/nativemode/prociso"
)

func TestMonitorProcess(t *testing.T) {
	if os.Getenv("REIMS_TEST_MONITOR_CHILD") != "1" {
		return
	}
	time.Sleep(30 * time.Second)
}

func monitorProcess(t *testing.T) journal.ProcessIdentity {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.Command(exe, "-test.run=^TestMonitorProcess$")
	child.Env = append(os.Environ(), "REIMS_TEST_MONITOR_CHILD=1")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = child.Wait(); close(done) }()
	t.Cleanup(func() { _ = child.Process.Kill(); <-done })
	id := journal.ProcessIdentity{PID: uint32(child.Process.Pid)}
	id.CreateTime100ns, _ = journal.ProcessCreateTime100ns(id.PID)
	if id.CreateTime100ns <= 0 {
		t.Fatal("unverified test child")
	}
	return id
}

func TestMonitorCrashHangAndCleanExit(t *testing.T) {
	for _, kind := range []string{"crash", "hung-pipe", "hung-overlay", "hung-before-binding", "stage", "completed"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
			defer cancel()
			store := journal.NewStore(t.TempDir())
			j := journal.NewSessionJournal("")
			j.Agent = monitorProcess(t)
			j.State = journal.StateRestoreHost
			j.HostMutations.OneShotPhase = journal.WALIntentPending
			if kind == "completed" {
				j.State = journal.StateCompleted
				j.HostMutations.OneShotPhase = journal.WALRestored
			}
			vmm := monitorProcess(t)
			j.VM.VMMPID, j.VM.CreateTime100ns = vmm.PID, vmm.CreateTime100ns
			if err := store.Save(&j); err != nil {
				t.Fatal(err)
			}
			var order []string
			kill := func(id journal.ProcessIdentity) error {
				return prociso.TerminateProcessByIdentity(id.PID, id.CreateTime100ns, 2*time.Second)
			}
			w := Watchdog{Store: store, Ops: WatchdogOps{
				SendSoftExit: func(context.Context) (bool, error) {
					order = append(order, "soft")
					return false, errors.New("unresponsive")
				},
				TerminateAgentWait: func(context.Context, time.Duration) error { order = append(order, "kill"); return kill(j.Agent) },
				WaitVMMExit: func(ctx context.Context, pid uint32, ct int64, _ time.Duration) error {
					order = append(order, "vmm")
					if pid != vmm.PID || ct != vmm.CreateTime100ns {
						return errors.New("wrong VMM")
					}
					if err := kill(vmm); err != nil {
						return err
					}
					return prociso.WaitProcessExit(ctx, pid, uint64(ct))
				},
				RestoreDesktopFirst: func(bool) error { order = append(order, "desktop"); return nil },
				RestoreHostWAL: func(_ context.Context, st *journal.Store, current *journal.SessionJournal) error {
					order = append(order, "wal")
					if lock, err := st.TryAcquireSessionLock(); err == nil {
						lock.Release()
						return errors.New("missing session lock")
					}
					if lock, err := st.TryAcquireRecoveryLock(); err == nil {
						lock.Release()
						return errors.New("missing recovery lock")
					}
					return current.TransitionOneShotPhase(journal.WALRestored)
				},
				RelaunchWails: func(context.Context) error { order = append(order, "desktop-client"); return nil },
			}}
			m := Monitor{Agent: j.Agent, Interval: 10 * time.Millisecond, HangTimeout: 150 * time.Millisecond,
				Ping: func(ctx context.Context) (Heartbeat, error) {
					switch kind {
					case "crash", "completed":
						if err := kill(j.Agent); err != nil {
							return Heartbeat{}, err
						}
						fallthrough
					case "hung-pipe":
						<-ctx.Done()
						return Heartbeat{}, ctx.Err()
					}
					return Heartbeat{Phase: j.State, OverlayResponsive: kind != "hung-overlay"}, nil
				}}
			if kind == "stage" {
				m.StageTimeout = func(journal.SessionState) time.Duration { return 60 * time.Millisecond }
			}
			if kind == "hung-before-binding" {
				ready := false
				m.Ready = func() error { ready = true; return nil }
				m.Bound = func(context.Context, *journal.SessionJournal) error {
					return errors.New("unexpected binding before handoff")
				}
				m.Ping = func(ctx context.Context) (Heartbeat, error) {
					if !ready {
						return Heartbeat{OverlayResponsive: true}, nil
					}
					<-ctx.Done()
					return Heartbeat{}, ctx.Err()
				}
			}
			if kind == "crash" || kind == "completed" {
				m.HangTimeout = 4 * time.Second
			}
			start := time.Now()
			if err := w.Run(ctx, m); err != nil {
				t.Fatal(err)
			}
			elapsed := time.Since(start)
			t.Logf("%s to completion %s", kind, elapsed)
			want := "soft kill vmm desktop wal desktop-client"
			if kind == "crash" {
				want = "vmm desktop wal desktop-client"
				if elapsed > 2*time.Second {
					t.Fatal("crash waited for heartbeat timeout")
				}
			}
			if kind == "completed" {
				want = ""
			}
			if got := strings.Join(order, " "); got != want {
				t.Fatalf("order %q want %q", got, want)
			}
			restored, ok, err := store.Load()
			if err != nil || !ok || restored.NeedsRecovery() {
				t.Fatalf("recovery incomplete: %+v %v", restored, err)
			}
			if err := w.Run(ctx, Monitor{Agent: j.Agent, Ping: func(context.Context) (Heartbeat, error) { return Heartbeat{}, nil }}); err != nil || strings.Join(order, " ") != want {
				t.Fatal("replayed completed WAL", err)
			}
		})
	}
}
