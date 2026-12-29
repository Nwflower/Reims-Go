package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/linux/vmmdriver"
	"github.com/Nwflower/reims-go/internal/nativemode/handoff"
	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/internal/nativemode/prociso"
	vmsvc "github.com/Nwflower/reims-go/internal/service/vm"
)

type nativeTestDriver struct {
	*vmmdriver.Driver
	otherState string
	snapshot   func()
}

func (d *nativeTestDriver) List(ctx context.Context) ([]driver.VMInfo, error) {
	vms, err := d.Driver.List(ctx)
	return append(vms, driver.VMInfo{Name: "other", State: d.otherState}), err
}

func (d *nativeTestDriver) RunSnapshot(context.Context, string, string, string, io.Writer, io.Writer) error {
	d.snapshot()
	return nil
}

func TestHandoffDrainsSnapshotRestoreBeforeLiveProbe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, d, _ := newNativeTestApp(t)
		finish := make(chan struct{})
		d.snapshot = func() { <-finish; d.otherState = "running" }
		restored, done := make(chan error, 1), make(chan error, 1)
		go func() { restored <- a.RestoreSnapshot(d.ID(), "linux", "before") }()
		synctest.Wait()
		if a.vm.mutations != 1 {
			t.Fatal("restore not tracked")
		}
		go func() { done <- a.StartVMNativeMode(d.ID(), "linux") }()
		synctest.Wait()
		if a.shell.quitMode != nativeHandoff || len(done) != 0 {
			t.Fatal("handoff did not drain restore")
		}
		close(finish)
		if err := <-restored; err != nil {
			t.Fatal(err)
		}
		if err := <-done; !errors.Is(err, handoff.ErrActiveVMExists) {
			t.Fatal(err)
		}
		checkNativeRollback(t, a)
	})
}

func newNativeTestApp(t *testing.T) (*App, *nativeTestDriver, *vmsvc.NativeHandoffRequest) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(root, "location.json"))
	d := &nativeTestDriver{
		Driver:     vmmdriver.Options{DataRoot: func() string { return root }}.NewDriver(),
		otherState: "stopped",
	}
	dir := filepath.Join(root, vmmdriver.VMRoot, "linux")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := driver.WriteOwnerDriver(dir, d.ID()); err != nil {
		t.Fatal(err)
	}
	const cfg = `{"name":"linux","display":{"enabled":true,"window":true}}`
	if err := os.WriteFile(filepath.Join(dir, "reims-vmm.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	a := newDisplayTestApp(t, d)
	attachUI(a, t.Context(), contractUI{emit: func(string, ...any) {}})
	a.cfg.DataRoot = root
	req := &vmsvc.NativeHandoffRequest{
		AgentExe: "agent", VMMExe: "vmm", OverlayAckWait: 3 * time.Second,
		SpawnAgent: func(string, []string, string) (*prociso.ManagedProcess, error) {
			t.Error("unexpected agent launch")
			return nil, errors.New("unexpected launch")
		},
	}
	a.shell.nativeRuntime = func(context.Context, *config.Config, string) (vmsvc.NativeHandoffRequest, error) {
		return *req, nil
	}
	return a, d, req
}

func checkNativeRollback(t *testing.T, a *App) {
	t.Helper()
	if a.shell.allowQuit || a.shell.quitMode != "" {
		t.Fatalf("rollback left allowQuit=%t mode=%q", a.shell.allowQuit, a.shell.quitMode)
	}
	ctx, done, err := a.beginVMCreate()
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	if ctx.Err() != nil {
		t.Fatalf("new create inherited cancellation: %v", ctx.Err())
	}
}

func TestStartVMNativeModeFreezesAndDrainsBeforeEnumeration(t *testing.T) {
	a, d, _ := newNativeTestApp(t)
	create, release, err := a.beginVMCreate()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- a.StartVMNativeMode(d.ID(), "linux") }()
	select {
	case <-create.Done():
	case <-time.After(3 * time.Second):
		release()
		t.Fatal("pending create was not canceled")
	}
	for _, launch := range []func(string, string) error{a.StartVM, a.ResumeVM, a.StartVMNativeMode} {
		if err := launch(d.ID(), "linux"); err == nil {
			t.Error("concurrent launch accepted")
		}
	}
	if _, end, err := a.beginVMCreate(); err == nil {
		end()
		t.Error("concurrent create accepted")
	}
	a.QuitApp()
	if !a.beforeClose(t.Context()) {
		t.Error("window close bypassed handoff")
	}
	// This VM only appears as running when the in-flight operation completes.
	d.otherState = "running"
	release()
	if err := <-done; !errors.Is(err, handoff.ErrActiveVMExists) {
		t.Fatalf("handoff = %v, want running VM rejection", err)
	}
	checkNativeRollback(t, a)
}

func TestNativeDrainTimeoutAndCancellationAllowRetry(t *testing.T) {
	for _, want := range []error{context.Canceled, context.DeadlineExceeded} {
		t.Run(want.Error(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				a, d, _ := newNativeTestApp(t)
				a.lifetime, a.cancelPlugins = context.WithCancel(t.Context())
				release, err := a.beginVMStart()
				if err != nil {
					t.Fatal(err)
				}
				done := make(chan error, 1)
				start := time.Now()
				go func() { done <- a.StartVMNativeMode(d.ID(), "linux") }()
				synctest.Wait()
				a.mu.Lock()
				mode := a.shell.quitMode
				a.mu.Unlock()
				if mode != nativeHandoff {
					t.Fatal("not draining")
				}
				if want == context.Canceled {
					a.cancelPlugins()
				}
				if err := <-done; !errors.Is(err, want) {
					t.Fatal(err)
				}
				if want == context.DeadlineExceeded && time.Since(start) != 30*time.Second {
					t.Fatalf("drain took %v", time.Since(start))
				}
				checkNativeRollback(t, a)
				// A new operation can join the unfinished generation after rollback.
				second, err := a.beginVMStart()
				if err != nil {
					t.Fatal(err)
				}
				release()
				a.lifetime, a.cancelPlugins = context.WithCancel(t.Context())
				d.otherState = "running"
				go func() { done <- a.StartVMNativeMode(d.ID(), "linux") }()
				synctest.Wait()
				if a.shell.quitMode != nativeHandoff {
					t.Fatal("retry did not wait for second operation")
				}
				second()
				if err := <-done; !errors.Is(err, handoff.ErrActiveVMExists) {
					t.Fatal(err)
				}
				checkNativeRollback(t, a)
			})
		})
	}
}

func TestNativeFreezeRejectsDiskAndConfigurationChanges(t *testing.T) {
	a, d, _ := newNativeTestApp(t)
	id, name := d.ID(), "linux"
	a.shell.quitMode = nativeHandoff
	want := i18n.T(a.cfg.Locale, "quitInProgress")
	for op, run := range map[string]func() error{
		"snapshot":        func() error { return a.CreateSnapshot(id, name, "before") },
		"restore":         func() error { return a.RestoreSnapshot(id, name, "before") },
		"delete snapshot": func() error { return a.DeleteSnapshot(id, name, "before") },
		"clone":           func() error { return a.CloneVMCoW(id, name, "copy") },
		"delete":          func() error { return a.DeleteVM(id, name, false) },
		"suspend":         func() error { return a.SuspendVM(id, name) },
		"discard":         func() error { return a.DiscardSuspend(id, name) },
		"resize":          func() error { _, err := a.ResizeVMDisk(id, name, "80G"); return err },
		"compact":         func() error { _, err := a.CompactVMDisk(id, name); return err },
		"optimize":        func() error { _, err := a.OptimizeVMDisk(id, name); return err },
		"eject":           func() error { return a.EjectInstaller(id, name) },
		"settings":        func() error { return a.SetDriverOptions(id, name, map[string]any{"cpu": 2}) },
		"arm-network":     func() error { return a.ApplyARMNetwork(name, "eth0") },
		"usb":             func() error { _, err := a.SetVMUSB(name, "dev1", true); return err },
		"timezone":        func() error { _, err := a.SetVMTimezone(id, name, "UTC"); return err },
		"affinity":        func() error { _, err := a.SetVMAffinity(id, name, VMAffinityUpdate{}); return err },
		"drive-share":     func() error { _, err := a.SetVMDriveShareSettings(name, true, nil); return err },
		"note":            func() error { return a.SetVMNote(id, name, "hello") },
		"ssh-user":        func() error { return a.SetVMSSHUser(id, name, "ubuntu") },
	} {
		if err := run(); err == nil || err.Error() != want {
			t.Errorf("%s: %v, want %q", op, err, want)
		}
	}
}

func TestNativeExitUnconfirmedKeepsFreeze(t *testing.T) {
	a, _, _ := newNativeTestApp(t)
	err := a.quitApp(nativeHandoff, func(context.Context) error { return vmsvc.ErrAgentTerminationUnconfirmed })
	if !errors.Is(err, vmsvc.ErrAgentTerminationUnconfirmed) || a.shell.quitMode != nativeHandoff || a.shell.allowQuit {
		t.Fatal(err)
	}
	if end, err := a.beginVMStart(); err == nil {
		end()
		t.Fatal("launch accepted")
	}
}

func TestNativeAgentHelper(t *testing.T) {
	if len(os.Args) < 6 || os.Args[len(os.Args)-5] != "--" {
		t.Skip("helper process")
	}
	args := os.Args[len(os.Args)-4:]
	mode, root, ep, ticket := args[0], args[1], args[2], args[3]
	switch mode {
	case "exit":
		return
	case "ack":
		c, err := prociso.DialLocalIPC(ep, ticket)
		if err != nil {
			t.Fatal(err)
		}
		if err = c.Call("overlay_ready", nil, nil); err != nil {
			t.Fatal(err)
		}
		_ = c.Close()
	case "soft", "hung":
		store := journal.NewStore(root)
		j := journal.NewSessionJournal("")
		if err := j.SetCurrentAgentIdentity(); err != nil {
			t.Fatal(err)
		}
		if err := store.Save(&j); err != nil {
			t.Fatal(err)
		}
		if mode == "soft" {
			tickets := journal.NewTicketStore(time.Minute)
			token, err := tickets.Issue()
			if err != nil {
				t.Fatal(err)
			}
			stop := make(chan struct{})
			srv, err := prociso.NewLocalIPCServer("reims-test-"+j.SessionID, tickets, func(_ prociso.PeerIdentity, req prociso.IPCRequest) prociso.IPCResponse {
				if req.Method != "soft_exit" {
					return prociso.IPCResponse{Error: "bad method"}
				}
				close(stop)
				return prociso.IPCResponse{OK: true}
			})
			if err != nil {
				t.Fatal(err)
			}
			defer srv.Close()
			raw, _ := json.Marshal(map[string]any{"agent_pid": j.Agent.PID, "agent_create_time_100ns": j.Agent.CreateTime100ns, "endpoint": srv.Endpoint(), "ticket": token})
			if err := os.WriteFile(filepath.Join(store.Dir(), "agent-ipc.json"), raw, 0600); err != nil {
				t.Fatal(err)
			}
			<-stop
			j.State = journal.StateFailed
			if err := store.Save(&j); err != nil {
				t.Fatal(err)
			}
			return
		}
	}
	time.Sleep(15 * time.Second)
}

func nativeHelperSpawner(t *testing.T, mode string, after func(map[string]string)) func(string, []string, string) (*prociso.ManagedProcess, error) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	job, err := prociso.NewRuntimeJob()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(job.Close)
	return func(exeName string, args []string, dir string) (*prociso.ManagedProcess, error) {
		flags := make(map[string]string)
		for i := 1; i+1 < len(args); i += 2 {
			flags[args[i]] = args[i+1]
		}
		if exeName != "agent" || args[0] != "run" || flags["--vm-name"] != "linux" || flags["--vm-dir"] != dir || flags["--config"] != filepath.Join(dir, "reims-vmm.json") || flags["--vmm-exe"] != "vmm" {
			return nil, errors.New("incorrect agent invocation")
		}
		root, ep, ticket := flags["--data-root"], flags["--handoff-ack-pipe"], flags["--handoff-ack-ticket"]
		if mode != "timeout" {
			if _, err := handoff.ConsumeHandoffProof(flags["--handoff-proof"], root); err != nil {
				return nil, err
			}
		}
		if mode == "ack" {
			if c, err := prociso.DialLocalIPC(ep, "wrong-ticket"); err == nil {
				_ = c.Close()
				return nil, errors.New("invalid ticket accepted")
			}
		}
		p, err := prociso.SpawnInRuntimeJob(job, exe, []string{"-test.run=^TestNativeAgentHelper$", "--", mode, root, ep, ticket}, dir, true)
		if err == nil && after != nil {
			after(flags)
		}
		return p, err
	}
}

func TestHeadlessNativeHandoffCommitsAfterAgentAck(t *testing.T) {
	a, d, req := newNativeTestApp(t)
	a.ui.DetachUI()
	quit := make(chan struct{})
	a.shell.core.Quit = func() { close(quit) }
	req.SpawnAgent = nativeHelperSpawner(t, "ack", func(_ map[string]string) {
		if runtime.GOOS == "windows" {
			if release, err := config.AcquireVMMutation(a.cfg.DataRoot, "late writer"); !errors.Is(err, config.ErrVMAdmissionFrozen) {
				if release != nil {
					release()
				}
				t.Errorf("handoff allowed another writer: %v", err)
			}
		}
		select {
		case <-quit:
			t.Error("Core exited before ACK")
		default:
		}
	})
	if err := a.StartVMNativeMode(d.ID(), "linux"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-quit:
	default:
		t.Fatal("headless Core did not commit handoff")
	}
}

func TestStartVMNativeModeBindsTicketToLiveChild(t *testing.T) {
	for _, mode := range []string{"ack", "wrong-pid", "exit", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			a, d, req := newNativeTestApp(t)
			d.otherState = "suspended"
			var proof string
			req.SpawnAgent = nativeHelperSpawner(t, mode, func(flags map[string]string) {
				proof = flags["--handoff-proof"]
				if a.shell.allowQuit || a.shell.quitMode != nativeHandoff {
					t.Error("premature quit")
				}
				if mode == "wrong-pid" {
					client, err := prociso.DialLocalIPC(flags["--handoff-ack-pipe"], flags["--handoff-ack-ticket"])
					if err != nil {
						t.Fatal(err)
					}
					go func() { defer client.Close(); _ = client.Call("overlay_ready", nil, nil) }()
				}
			})
			if mode == "timeout" {
				req.OverlayAckWait = 30 * time.Millisecond
			}
			err := a.StartVMNativeMode(d.ID(), "linux")
			if mode == "ack" {
				if err != nil || !a.shell.allowQuit || a.beforeClose(t.Context()) {
					t.Fatalf("commit: %v, allowQuit=%t", err, a.shell.allowQuit)
				}
				return
			}
			if !errors.Is(err, handoff.ErrAgentLaunchUnconfirmed) || proof == "" {
				t.Fatalf("unexpected result: %v", err)
			}
			if _, statErr := os.Stat(proof); !os.IsNotExist(statErr) {
				t.Fatalf("proof survived rollback: %v", statErr)
			}
			if mode == "exit" && !strings.Contains(err.Error(), "exited") {
				t.Fatal(err)
			}
			if mode == "wrong-pid" && !strings.Contains(err.Error(), "launched agent") {
				t.Fatal(err)
			}
			if mode == "timeout" && !strings.Contains(err.Error(), "timed out") {
				t.Fatal(err)
			}
			checkNativeRollback(t, a)
		})
	}
}

func TestStartVMNativeModeCancellationClosesJournalAndAllowsRetry(t *testing.T) {
	for _, mode := range []string{"soft", "hung"} {
		t.Run(mode, func(t *testing.T) {
			a, d, req := newNativeTestApp(t)
			a.lifetime, a.cancelPlugins = context.WithCancel(t.Context())
			store := journal.NewStore(a.cfg.DataRoot)
			req.SpawnAgent = nativeHelperSpawner(t, mode, func(_ map[string]string) {
				deadline := time.Now().Add(5 * time.Second)
				for {
					_, exists, err := store.Load()
					_, ipcErr := os.Stat(filepath.Join(store.Dir(), "agent-ipc.json"))
					if exists && err == nil && (mode == "hung" || ipcErr == nil) {
						break
					}
					if time.Now().After(deadline) {
						t.Error("helper did not publish journal")
						break
					}
					time.Sleep(10 * time.Millisecond)
				}
				a.cancelPlugins()
			})
			err := a.StartVMNativeMode(d.ID(), "linux")
			if !errors.Is(err, handoff.ErrAgentLaunchUnconfirmed) {
				t.Fatal(err)
			}
			checkNativeRollback(t, a)
			j, exists, err := store.Load()
			if err != nil || !exists || j.NeedsRecovery() || (mode == "soft" && j.RecoveryOwner != "") || (mode == "hung" && j.RecoveryOwner != "wails") {
				t.Fatalf("failed rollback: journal=%+v err=%v", j, err)
			}
			if alive, err := journal.ProcessAliveCheck(j.Agent.PID, j.Agent.CreateTime100ns); err != nil || alive {
				t.Fatalf("agent alive=%t err=%v", alive, err)
			}
			a.lifetime, a.cancelPlugins = context.WithCancel(t.Context())
			req.SpawnAgent = nativeHelperSpawner(t, "ack", nil)
			if err := a.StartVMNativeMode(d.ID(), "linux"); err != nil || !a.shell.allowQuit {
				t.Fatalf("retry: %v", err)
			}
		})
	}
}
