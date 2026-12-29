package supervisor

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/nativemode/budget"
	"github.com/Nwflower/reims-go/internal/nativemode/firstframe"
	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/internal/nativemode/overlay"
)

type fakeRuntime struct {
	launchSeq       atomic.Uint64
	launchErr       error
	launchFailPID   uint32
	launchFailCT    int64
	firstFrameErrs  []error
	firstFrameCalls int
	acpiOutcomes    []GracefulOutcome
	acpiErrs        []error
	acpiCalls       int
	waitGraceCalls  int
	forceCalls      int
	lastForceGen    uint64
	suspendErr      error
	verifyStopErr   error
	exitCodes       []int
	exitIdx         int
	waitExitErr     error
	stopped         bool
}

func (r *fakeRuntime) LaunchAndWaitReady(context.Context) (RuntimeLaunchInfo, error) {
	gen := r.launchSeq.Add(1)
	r.stopped = false
	if r.launchErr != nil {
		return RuntimeLaunchInfo{
			SessionGen:      gen,
			VMMPID:          r.launchFailPID,
			CreateTime100ns: r.launchFailCT,
		}, r.launchErr
	}
	return RuntimeLaunchInfo{
		SessionGen:      gen,
		VMMPID:          uint32(5000 + gen),
		CreateTime100ns: int64(100000 + gen),
		SuspendOption:   overlay.SuspendOption{PersistentSupported: true, ParkSupported: true},
	}, nil
}

func (r *fakeRuntime) AbortUnready(context.Context) error { return nil }

func (r *fakeRuntime) WaitFirstFrame(context.Context, uint64) (firstframe.Result, error) {
	idx := r.firstFrameCalls
	r.firstFrameCalls++
	if idx < len(r.firstFrameErrs) && r.firstFrameErrs[idx] != nil {
		return firstframe.Result{}, r.firstFrameErrs[idx]
	}
	return firstframe.Result{Mode: firstframe.ModeVerified, WindowGen: 1, Width: 1920, Height: 1080, FrameCount: 1}, nil
}

func (r *fakeRuntime) RequestGracefulShutdown(context.Context, uint64) (GracefulOutcome, error) {
	idx := r.acpiCalls
	r.acpiCalls++
	outcome := GracefulSentAck
	if idx < len(r.acpiOutcomes) {
		outcome = r.acpiOutcomes[idx]
	}
	var err error
	if idx < len(r.acpiErrs) {
		err = r.acpiErrs[idx]
	}
	return outcome, err
}

func (r *fakeRuntime) WaitGracefulExit(_ context.Context, gen uint64) (RuntimeExitEvent, error) {
	r.waitGraceCalls++
	return RuntimeExitEvent{SessionGen: gen}, driver.ErrGracefulShutdownTimeout
}

func (r *fakeRuntime) ForceStop(_ context.Context, gen uint64) error {
	r.forceCalls++
	r.lastForceGen = gen
	return nil
}

func (r *fakeRuntime) Suspend(context.Context, uint64, bool) error { return r.suspendErr }

func (r *fakeRuntime) WaitExit(_ context.Context, gen uint64) (RuntimeExitEvent, error) {
	if r.waitExitErr != nil {
		return RuntimeExitEvent{SessionGen: gen}, r.waitExitErr
	}
	r.stopped = true
	code := 0
	if r.exitIdx < len(r.exitCodes) {
		code = r.exitCodes[r.exitIdx]
		r.exitIdx++
	}
	return RuntimeExitEvent{SessionGen: gen, ExitCode: code}, nil
}

func (r *fakeRuntime) VerifyStopped(context.Context, uint64) (bool, error) {
	if r.verifyStopErr != nil {
		return false, r.verifyStopErr
	}
	return r.stopped, nil
}

func (r *fakeRuntime) FocusGuest(context.Context, uint64) error { return nil }

type fakeHost struct {
	reclaimErr         error
	restoreErrFirst    error
	restoreCalls       int
	lastBypassRM       bool
	desktopRestored    bool
	wailsRelaunched    bool
	desktopOrderBefore bool
}

func (h *fakeHost) CheckNoRunningVMs(context.Context) error        { return nil }
func (h *fakeHost) CheckIndependentSurvival(context.Context) error { return nil }
func (h *fakeHost) ArmWatchdogAndBroker(context.Context) error     { return nil }
func (h *fakeHost) DetachWailsAndWaitExit(context.Context) error   { return nil }
func (h *fakeHost) ReclaimHost(context.Context, *journal.SessionJournal) error {
	return h.reclaimErr
}
func (h *fakeHost) SampleBudget(context.Context) budget.Result {
	return budget.Result{Status: budget.StatusOK, SafeGuestRAMMiB: 10000, RequestedGuestRAM: 4096}
}
func (h *fakeHost) ApplyBestEffortTuning(context.Context, uint32, *journal.SessionJournal) error {
	return nil
}
func (h *fakeHost) RestoreDesktopFirst(bool) error {
	h.desktopRestored = true
	if h.restoreCalls == 0 {
		h.desktopOrderBefore = true
	}
	return nil
}
func (h *fakeHost) RestoreReclaimedHost(_ context.Context, _ *journal.SessionJournal, bypassRM bool) error {
	h.restoreCalls++
	h.lastBypassRM = bypassRM
	if h.restoreCalls == 1 && h.restoreErrFirst != nil {
		return h.restoreErrFirst
	}
	return nil
}
func (h *fakeHost) RelaunchWails(context.Context) error {
	h.wailsRelaunched = true
	return nil
}

type fakeOverlay struct {
	cards []overlay.CardState
}

func (o *fakeOverlay) UpdateSync(st overlay.CardState) error {
	o.cards = append(o.cards, st)
	return nil
}

func TestSupervisorPreFrameEscapeForceGenBindingAndSingleShotACPI(t *testing.T) {
	store := journal.NewStore(t.TempDir())
	rt := &fakeRuntime{
		firstFrameErrs: []error{firstframe.ErrTimeout, nil},
		// 1st ACPI: not_sent (releases claim so 2nd can send); 2nd ACPI: SentAck + timeout;
		// 3rd is ContinueWait -> calls WaitGracefulExit WITHOUT re-calling RequestGracefulShutdown!
		acpiOutcomes: []GracefulOutcome{GracefulNotSent, GracefulSentAck},
		acpiErrs:     []error{errors.New("pipe busy"), driver.ErrGracefulShutdownTimeout},
	}
	host := &fakeHost{}
	ovl := &fakeOverlay{}
	evCh := make(chan PromptEvent, 16)

	// 1. PreFrameEscape: ACPI not_sent -> retry ACPI SentAck timeout -> PreFrameEscape shows ForceStop button!
	evCh <- PromptEvent{Kind: "action", SessionGen: 1, Action: overlay.ActionShutdown}
	evCh <- PromptEvent{Kind: "action", SessionGen: 1, Action: overlay.ActionShutdown}
	// Esc returns ONLY to WaitFirstFrame (second WaitFirstFrame succeeds!).
	evCh <- PromptEvent{Kind: "action", SessionGen: 1, Action: overlay.ActionCancel}
	// 2. ActiveGuest: hotkey -> ExitPrompt (already ACPI-claimed -> ForceConfirm card).
	evCh <- PromptEvent{Kind: "hotkey", SessionGen: 1, Hotkey: "Ctrl+Shift+F", Channel: overlay.ChannelKeyboardHook}
	// ContinueWait MUST NOT re-send ACPI (calls WaitGracefulExit instead).
	evCh <- PromptEvent{Kind: "action", SessionGen: 1, Action: overlay.ActionContinueWait}
	// Stale SessionGen ForceStop MUST be ignored!
	evCh <- PromptEvent{Kind: "action", SessionGen: 999, Action: overlay.ActionForceStop}
	// Missing SessionGen ForceStop MUST be ignored!
	evCh <- PromptEvent{Kind: "action", SessionGen: 0, Action: overlay.ActionForceStop}
	// Exact matching SessionGen ForceStop succeeds!
	evCh <- PromptEvent{Kind: "action", SessionGen: 1, Action: overlay.ActionForceStop}

	sup := New(Config{
		VMName:           "ubuntu-dev",
		DriverID:         "reims.driver.linux-vmm",
		ShellWasExplorer: true,
		Store:            store,
		Runtime:          rt,
		Host:             host,
		Overlay:          ovl,
		Events:           evCh,
	})
	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("Supervisor.Run: %v", err)
	}
	if sup.State() != journal.StateCompleted {
		t.Fatalf("final state = %s, want completed", sup.State())
	}
	if rt.acpiCalls != 2 || rt.waitGraceCalls != 1 {
		t.Fatalf("acpiCalls=%d waitGraceCalls=%d, want (2, 1)", rt.acpiCalls, rt.waitGraceCalls)
	}
	if rt.forceCalls != 1 || rt.lastForceGen != 1 {
		t.Fatalf("forceCalls = (%d, gen=%d), want (1, 1)", rt.forceCalls, rt.lastForceGen)
	}
	if !host.desktopRestored || !host.desktopOrderBefore || !host.wailsRelaunched {
		t.Fatalf("host restore order invalid: %+v", host)
	}
	// Verify PreFrameEscape offered ForceStop after pre-frame ACPI timeout.
	sawPreFrameForce := false
	for _, c := range ovl.cards {
		if c.Mode == overlay.ModePreFrameEscape && len(c.Buttons) == 2 && c.Buttons[1].Action == overlay.ActionForceStop {
			sawPreFrameForce = true
		}
	}
	if !sawPreFrameForce {
		t.Fatal("PreFrameEscape must offer ActionForceStop after pre-frame ACPI timeout")
	}
}

func TestSupervisorRefusesRestoreWhenVMMExitUnconfirmed(t *testing.T) {
	store := journal.NewStore(t.TempDir())
	rt := &fakeRuntime{
		waitExitErr: errors.New("wait timed out"),
	}
	host := &fakeHost{}
	evCh := make(chan PromptEvent, 4)
	evCh <- PromptEvent{Kind: "vmm_exited", SessionGen: 1, ExitCode: 0}

	sup := New(Config{
		VMName:           "ubuntu-dev",
		DriverID:         "reims.driver.linux-vmm",
		ShellWasExplorer: true,
		Store:            store,
		Runtime:          rt,
		Host:             host,
		Overlay:          &fakeOverlay{},
		Events:           evCh,
	})
	err := sup.Run(context.Background())
	if !errors.Is(err, ErrVMMExitUnconfirmed) {
		t.Fatalf("Run err = %v, want ErrVMMExitUnconfirmed", err)
	}
	if host.restoreCalls != 0 || sup.State() == journal.StateCompleted {
		t.Fatalf("host must NOT complete restore while VMM exit is unconfirmed (restoreCalls=%d state=%s)", host.restoreCalls, sup.State())
	}
}

func TestSupervisorGuestColdRebootExitCode10AndBrokerLostDegradation(t *testing.T) {
	store := journal.NewStore(t.TempDir())
	rt := &fakeRuntime{
		exitCodes: []int{ExitCodeReboot, 0},
	}
	host := &fakeHost{
		restoreErrFirst: ErrBrokerLost,
	}
	evCh := make(chan PromptEvent, 8)
	// First launch: guest self-reboots with exit code 10 (stale gen=99 ignored!).
	evCh <- PromptEvent{Kind: "vmm_exited", SessionGen: 99, ExitCode: 0}
	evCh <- PromptEvent{Kind: "vmm_exited", SessionGen: 1, ExitCode: ExitCodeReboot}
	// Second launch (gen=2): broker dies during ActiveGuest, then hotkey + Shutdown.
	evCh <- PromptEvent{Kind: "broker_lost"}
	evCh <- PromptEvent{Kind: "hotkey", SessionGen: 2, Hotkey: "Ctrl+Shift+F", Channel: overlay.ChannelEngineIPC}
	evCh <- PromptEvent{Kind: "action", SessionGen: 2, Action: overlay.ActionShutdown}

	sup := New(Config{
		VMName:           "ubuntu-dev",
		DriverID:         "reims.driver.linux-vmm",
		ShellWasExplorer: true,
		Store:            store,
		Runtime:          rt,
		Host:             host,
		Overlay:          &fakeOverlay{},
		Events:           evCh,
	})
	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("Supervisor.Run: %v", err)
	}
	if rt.launchSeq.Load() != 2 {
		t.Fatalf("launch count = %d, want 2 (exit code 10 must loop through LaunchRuntime)", rt.launchSeq.Load())
	}
	if !host.lastBypassRM {
		t.Fatal("expected RestoreReclaimedHost to bypass RM after broker_lost")
	}
}

func TestWatchdogDeadlockFreeTakeoverAndSoftExitSkipKill(t *testing.T) {
	store := journal.NewStore(t.TempDir())
	sessLock, err := store.TryAcquireSessionLock()
	if err != nil {
		t.Fatalf("TryAcquireSessionLock: %v", err)
	}
	recLock, err := store.TryAcquireRecoveryLock()
	if err != nil {
		t.Fatalf("TryAcquireRecoveryLock: %v", err)
	}
	j := journal.NewSessionJournal("nm-hung-agent")
	j.State = journal.StateRestoreHost
	j.HostMutations.ShellWasExplorer = true
	j.VM = journal.VMRecord{VMMPID: 6123, CreateTime100ns: 777777}
	j.BeginRecovery("agent", 133799040000000000)
	if err := store.Save(&j); err != nil {
		t.Fatalf("Save: %v", err)
	}

	var steps []string
	wd := &Watchdog{
		Store: store,
		Ops: WatchdogOps{
			SendSoftExit: func(context.Context) (bool, error) {
				steps = append(steps, "soft_exit")
				return false, errors.New("hung")
			},
			TerminateAgentWait: func(context.Context, time.Duration) error {
				steps = append(steps, "terminate_agent_wait")
				recLock.Release()
				sessLock.Release()
				return nil
			},
			WaitVMMExit: func(_ context.Context, pid uint32, ct int64, _ time.Duration) error {
				steps = append(steps, "wait_vmm_exit")
				if pid != 6123 || ct != 777777 {
					t.Fatalf("unexpected VMM identity: pid=%d ct=%d", pid, ct)
				}
				return nil
			},
			RestoreDesktopFirst: func(shell bool) error {
				steps = append(steps, "restore_desktop_first")
				if !shell {
					t.Fatal("expected ShellWasExplorer=true")
				}
				return nil
			},
			RestoreHostWAL: func(_ context.Context, _ *journal.Store, jj *journal.SessionJournal) error {
				steps = append(steps, "restore_wal")
				if jj.RecoveryOwner != "watchdog" || jj.RecoveryStartedAt != 133799040000000000 {
					t.Fatalf("recovery header = (%q, %d), want immutable timestamp", jj.RecoveryOwner, jj.RecoveryStartedAt)
				}
				return nil
			},
			RelaunchWails: func(context.Context) error {
				steps = append(steps, "relaunch_wails")
				return nil
			},
			Now100ns: func() int64 { return 133799049999999999 },
		},
	}

	if err := wd.TakeoverHungAgent(context.Background()); err != nil {
		t.Fatalf("TakeoverHungAgent: %v", err)
	}
	want := []string{"soft_exit", "terminate_agent_wait", "wait_vmm_exit", "restore_desktop_first", "restore_wal", "relaunch_wails"}
	if len(steps) != len(want) {
		t.Fatalf("steps = %v, want %v", steps, want)
	}
	for i := range want {
		if steps[i] != want[i] {
			t.Fatalf("step[%d] = %q, want %q", i, steps[i], want[i])
		}
	}

	// Verify soft-exit confirmed exit skips TerminateAgentWait AND pending items return ErrRecoveryIncomplete!
	j2 := journal.NewSessionJournal("nm-soft-exit-pending")
	j2.State = journal.StateActiveGuest
	j2.HostMutations.OneShotTokenID = "tok-unrevoked"
	j2.HostMutations.OneShotPhase = journal.WALCommitted
	_ = store.Save(&j2)
	killed := false
	wd2 := &Watchdog{
		Store: store,
		Ops: WatchdogOps{
			SendSoftExit:       func(context.Context) (bool, error) { return true, nil },
			TerminateAgentWait: func(context.Context, time.Duration) error { killed = true; return nil },
		},
	}
	if err := wd2.TakeoverHungAgent(context.Background()); !errors.Is(err, ErrRecoveryIncomplete) {
		t.Fatalf("TakeoverHungAgent(pending one-shot) = %v, want ErrRecoveryIncomplete", err)
	}
	if killed {
		t.Fatal("TerminateAgentWait must NOT run when SendSoftExit confirmed Agent exited cleanly")
	}
}

func TestSupervisorLaunchFailurePersistsVMMIdentityAndAgentID(t *testing.T) {
	store := journal.NewStore(t.TempDir())
	rt := &fakeRuntime{
		launchErr:     errors.New("ready handshake timed out"),
		launchFailPID: 7331,
		launchFailCT:  987654321,
		waitExitErr:   errors.New("abort wait timed out"),
	}
	host := &fakeHost{}
	sup := New(Config{
		VMName:           "ubuntu-dev",
		DriverID:         "reims.driver.linux-vmm",
		ShellWasExplorer: true,
		Store:            store,
		Runtime:          rt,
		Host:             host,
		Overlay:          &fakeOverlay{},
		Events:           make(chan PromptEvent),
	})
	err := sup.Run(context.Background())
	if !errors.Is(err, ErrVMMExitUnconfirmed) {
		t.Fatalf("Run err = %v, want ErrVMMExitUnconfirmed", err)
	}
	loaded, exists, lErr := store.Load()
	if lErr != nil || !exists {
		t.Fatalf("Load journal: exists=%v err=%v", exists, lErr)
	}
	if loaded.Agent.PID == 0 || loaded.Agent.CreateTime100ns == 0 {
		t.Fatalf("Agent identity must be persisted in journal: %+v", loaded.Agent)
	}
	if loaded.VM.VMMPID != 7331 || loaded.VM.CreateTime100ns != 987654321 {
		t.Fatalf("Launch failure VMM identity lost from journal: %+v", loaded.VM)
	}
	if loaded.State == journal.StateCompleted {
		t.Fatal("journal with unconfirmed VMM exit must NEVER be marked completed")
	}
}

func TestSupervisorSuspendIndeterminateFailsClosedWhenVerifyErrors(t *testing.T) {
	store := journal.NewStore(t.TempDir())
	rt := &fakeRuntime{
		suspendErr:    ErrSuspendIndeterminate,
		verifyStopErr: errors.New("probe control pipe broken"),
	}
	evCh := make(chan PromptEvent, 4)
	evCh <- PromptEvent{Kind: "hotkey", SessionGen: 1, Hotkey: "Ctrl+Shift+F", Channel: overlay.ChannelKeyboardHook}
	evCh <- PromptEvent{Kind: "action", SessionGen: 1, Action: overlay.ActionSuspend}

	sup := New(Config{
		VMName:           "ubuntu-dev",
		DriverID:         "reims.driver.linux-vmm",
		ShellWasExplorer: true,
		Store:            store,
		Runtime:          rt,
		Host:             &fakeHost{},
		Overlay:          &fakeOverlay{},
		Events:           evCh,
	})
	err := sup.Run(context.Background())
	if !errors.Is(err, ErrSuspendIndeterminate) {
		t.Fatalf("Run err = %v, want ErrSuspendIndeterminate (fail closed without blind retry)", err)
	}
	if sup.State() == journal.StateCompleted {
		t.Fatal("must not mark completed when suspend indeterminate verification failed")
	}
}
