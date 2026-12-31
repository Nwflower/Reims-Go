package vm

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/lifecycle"
	"github.com/Nwflower/reims-go/internal/nativemode/handoff"
	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/internal/nativemode/prociso"
	"github.com/Nwflower/reims-go/internal/nativemode/reclaim"
	"github.com/Nwflower/reims-go/internal/plugin"
)

func newLifecycleForHandoffTest(t *testing.T, drv driver.Driver) *lifecycle.Service {
	t.Helper()
	reg := plugin.NewRegistry(nil)
	if err := reg.Register(plugin.PluginDef{
		Manifest: plugin.Manifest{ID: drv.ID() + ".plugin", Version: "1.0.0"},
		Source:   plugin.SourceBuiltin,
		Desired:  true,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			reg.RegisterGuestDriver(sc, drv.ID(), drv)
			return nil
		},
	}); err != nil {
		t.Fatalf("register driver: %v", err)
	}
	reg.Reconcile(context.Background())
	router := driver.NewRouter(reg, nil)
	return lifecycle.New(reg, router, nil)
}

type fakeFullDriver struct {
	id       string
	vms      []driver.VMInfo
	listErr  error
	active   bool
	probeErr error
	probes   int
	driver.Driver
}

func (d *fakeFullDriver) ID() string                        { return d.id }
func (d *fakeFullDriver) DisplayName() plugin.LocalizedText { return plugin.LocalizedText{} }
func (d *fakeFullDriver) RuntimeKind() string               { return "" }
func (d *fakeFullDriver) RuntimeAPIRange() string           { return "" }
func (d *fakeFullDriver) Capabilities() []string            { return nil }
func (d *fakeFullDriver) List(context.Context) ([]driver.VMInfo, error) {
	return d.vms, d.listErr
}

func (d *fakeFullDriver) HasActiveSessions(context.Context) (bool, error) {
	d.probes++
	return d.active, d.probeErr
}

func TestHandoffACKChild(t *testing.T) {
	if len(os.Args) < 4 || os.Args[len(os.Args)-3] != "--" {
		t.Skip("helper process")
	}
	c, err := prociso.DialLocalIPC(os.Args[len(os.Args)-2], os.Args[len(os.Args)-1])
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Call("overlay_ready", nil, nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Second)
}

func TestNativeHandoffServiceEndToEndOverlayAckAndFailClosed(t *testing.T) {
	drv := &fakeFullDriver{
		id:  "test.driver.vmm",
		vms: []driver.VMInfo{{DriverID: "test.driver.vmm", Name: "vm-1", State: "stopped"}},
	}
	lc := newLifecycleForHandoffTest(t, drv)
	gate := &handoff.LaunchGate{}
	svc := NewNativeHandoffService(gate, lc)
	root := t.TempDir()
	job, err := prociso.NewRuntimeJob()
	if err != nil {
		t.Fatal(err)
	}
	defer job.Close()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	// 1. Clean handoff: receives --handoff-ack-pipe / --handoff-ack-ticket, sends overlay_ready, commits quit!
	var quitCommitted bool
	var receivedProof string
	var desktop, digest string
	pinned := filepath.Join(root, "reims-go-v1.2.3.exe")
	if err := os.WriteFile(pinned, []byte("pinned test image"), 0600); err != nil {
		t.Fatal(err)
	}
	svc.desktopExecutable = func() (string, error) { return pinned, nil }
	if args, err := desktopRelaunchArgs(filepath.Join(root, "other.exe")); err != nil || len(args) != 0 {
		t.Fatal("untrusted image forwarded", args, err)
	}
	err = svc.HandoffToNativeAgent(context.Background(), NativeHandoffRequest{
		DataRoot:         root,
		AgentExe:         "reims-native-agent.exe",
		VMMExe:           "reims-vmm.exe",
		ConfigPath:       "reims-vmm.json",
		OverlayAckWait:   3 * time.Second,
		CheckIndependent: func(context.Context) error { return nil },
		SpawnAgent: func(_ string, args []string, _ string) (*prociso.ManagedProcess, error) {
			var pipeEp, tok string
			for i := 0; i < len(args)-1; i++ {
				switch args[i] {
				case "--wails-exe":
					desktop = args[i+1]
				case "--wails-sha256":
					digest = args[i+1]
				case "--handoff-proof":
					receivedProof = args[i+1]
				case "--handoff-ack-pipe":
					pipeEp = args[i+1]
				case "--handoff-ack-ticket":
					tok = args[i+1]
				}
			}
			return prociso.SpawnInRuntimeJob(job, exe, []string{"-test.run=^TestHandoffACKChild$", "--", pipeEp, tok}, root, true)
		},
		CommitShellQuit: func() error {
			quitCommitted = true
			return nil
		},
	})
	if err != nil || !quitCommitted || receivedProof == "" {
		t.Fatalf("clean handoff = (err=%v, quit=%v, proof=%q)", err, quitCommitted, receivedProof)
	}
	if hash, err := reclaim.HashFileSHA256(pinned); err != nil || desktop != pinned || digest != hash {
		t.Fatalf("desktop pin = %s %s (%v)", desktop, digest, err)
	}
	if _, err := handoff.ConsumeHandoffProof(receivedProof, root); err != nil {
		t.Fatalf("proof emitted by NativeHandoffService should be consumable: %v", err)
	}

	// 2. Driver list error through real lifecycle.Service MUST fail closed!
	drv.listErr = errors.New("sidecar disconnected")
	gate2 := &handoff.LaunchGate{}
	svc2 := NewNativeHandoffService(gate2, lc)
	err = svc2.HandoffToNativeAgent(context.Background(), NativeHandoffRequest{
		DataRoot:         root,
		AgentExe:         "reims-native-agent.exe",
		VMMExe:           "reims-vmm.exe",
		ConfigPath:       "reims-vmm.json",
		CheckIndependent: func(context.Context) error { return nil },
		CommitShellQuit:  func() error { return nil },
	})
	if !errors.Is(err, handoff.ErrDriverEnumerationUnknown) {
		t.Fatalf("driver list error = %v, want ErrDriverEnumerationUnknown", err)
	}
}

func TestDiscoverNativeHost(t *testing.T) {
	root := t.TempDir()
	self := filepath.Join(root, "reims-go-v1.2.3.exe")
	if _, err := discoverNativeHost(self); err == nil {
		t.Fatal("missing host accepted")
	}
	for _, name := range []string{"reims-native-agent", "reims-host"} {
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if got, err := discoverNativeHost(self); err != nil || got != path {
			t.Fatalf("host=%q, want %q: %v", got, path, err)
		}
	}
}

func TestHandoffRejectsUnlistedActiveSessionOrProbeError(t *testing.T) {
	for _, tc := range []struct {
		name   string
		active bool
		err    error
	}{
		{"missing VM with unreadable config", true, nil},
		{"session query failed", false, errors.New("session query unavailable")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			drv := &fakeFullDriver{id: "test.hidden", active: tc.active, probeErr: tc.err}
			svc := NewNativeHandoffService(nil, newLifecycleForHandoffTest(t, drv))
			err := svc.HandoffToNativeAgent(t.Context(), NativeHandoffRequest{
				DataRoot: t.TempDir(), AgentExe: "agent", VMMExe: "vmm", ConfigPath: "config",
				CheckIndependent: func(context.Context) error { t.Fatal("advanced past session check"); return nil },
				CommitShellQuit:  func() error { t.Fatal("unexpected exit"); return nil },
			})
			if !errors.Is(err, handoff.ErrDriverEnumerationUnknown) || drv.probes != 1 {
				t.Fatalf("err=%v probes=%d", err, drv.probes)
			}
		})
	}
}

type shortReplyWriter struct{}

func (shortReplyWriter) Write(p []byte) (int, error) { return len(p) - 1, nil }

func TestOverlayResponseDeliveryFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name string
		w    io.Writer
		want error
	}{
		{"short write", shortReplyWriter{}, io.ErrShortWrite},
		{"disconnected before receipt", io.Discard, io.EOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			committed := false
			var deliveryErr error
			response := prociso.IPCResponse{OK: true, OnDelivery: func(err error) { committed = err == nil; deliveryErr = err }}
			err := response.Deliver(tc.w, bufio.NewReader(strings.NewReader("")))
			if committed || !errors.Is(err, tc.want) || !errors.Is(deliveryErr, tc.want) {
				t.Fatalf("committed=%v err=%v callback=%v", committed, err, deliveryErr)
			}
		})
	}
}

type failedAgentStop struct{}

func (failedAgentStop) Wait(time.Duration) (bool, error)     { return false, errors.New("wait failed") }
func (failedAgentStop) TerminateAndWait(time.Duration) error { return errors.New("stop failed") }

func TestAgentStopFailureRetainsProtection(t *testing.T) {
	root := t.TempDir()
	if err := abortNativeAgent(t.Context(), root, failedAgentStop{}, journal.ProcessIdentity{}); !errors.Is(err, ErrAgentTerminationUnconfirmed) {
		t.Fatal(err)
	}
}

func TestAbortRecoveryNeverClosesForeignOrPendingJournal(t *testing.T) {
	store := journal.NewStore(t.TempDir())
	j := journal.NewSessionJournal("")
	j.Agent = journal.ProcessIdentity{PID: 42, CreateTime100ns: 100}
	if err := store.Save(&j); err != nil {
		t.Fatal(err)
	}
	other := j.Agent
	other.CreateTime100ns++
	if err := recoverAbortedHandoff(store, other); !errors.Is(err, journal.ErrIncompleteJournal) {
		t.Fatal(err)
	}
	j.HostMutations.OneShotPhase = journal.WALIntentPending
	if err := store.Save(&j); err != nil {
		t.Fatal(err)
	}
	if err := recoverAbortedHandoff(store, j.Agent); !errors.Is(err, journal.ErrIncompleteJournal) {
		t.Fatal(err)
	}
	if err := store.CheckPreflightClean(); !errors.Is(err, journal.ErrIncompleteJournal) {
		t.Fatal(err)
	}
}

func TestAbortRecoveryClosesRestoreHostAndRelaunchWailsStates(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range []journal.SessionState{journal.StateRestoreHost, journal.StateRelaunchWails} {
		t.Run(string(st), func(t *testing.T) {
			job, err := prociso.NewRuntimeJob()
			if err != nil {
				t.Fatal(err)
			}
			defer job.Close()
			proc, err := prociso.SpawnInRuntimeJob(job, exe, []string{"-test.run=^TestDoesNotExistForAbortRecovery$"}, t.TempDir(), true)
			if err != nil {
				t.Fatal(err)
			}
			defer proc.Close()
			exited, err := proc.Wait(5 * time.Second)
			if err != nil || !exited {
				t.Fatalf("spawn exited probe: exited=%v err=%v", exited, err)
			}
			store := journal.NewStore(t.TempDir())
			j := journal.NewSessionJournal("nm-abort-" + string(st))
			j.Agent = journal.ProcessIdentity{PID: proc.PID, CreateTime100ns: 123456}
			j.State = st
			if err := store.Save(&j); err != nil {
				t.Fatal(err)
			}
			if err := recoverAbortedHandoff(store, j.Agent); err != nil {
				t.Fatalf("recoverAbortedHandoff(%s): %v", st, err)
			}
			if err := store.CheckPreflightClean(); err != nil {
				t.Fatalf("CheckPreflightClean after %s abort recovery: %v", st, err)
			}
		})
	}
}

func TestCheckAgentRunningRejectsExitedProcess(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	job, err := prociso.NewRuntimeJob()
	if err != nil {
		t.Fatal(err)
	}
	defer job.Close()
	proc, err := prociso.SpawnInRuntimeJob(job, exe, []string{"-test.run=^TestDoesNotExistForHandoffCommit$"}, t.TempDir(), true)
	if err != nil {
		t.Fatal(err)
	}
	defer proc.Close()
	exited, err := proc.Wait(5 * time.Second)
	if err != nil || !exited {
		t.Fatalf("initial wait: exited=%v err=%v", exited, err)
	}
	for i := range 200 {
		if err := checkAgentRunning(proc); err == nil {
			t.Fatalf("iteration %d: checkAgentRunning accepted exited agent process", i)
		}
	}
}
