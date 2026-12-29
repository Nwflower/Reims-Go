// Package supervisor implements the complete frozen v1.5 Windows/Linux Native
// Mode state machine and deadlock-free Watchdog recovery controller specified
// in docs/specs/native-mode-windows-v1.md §4.3 & §4.4.
package supervisor

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/nativemode/budget"
	"github.com/Nwflower/reims-go/internal/nativemode/firstframe"
	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/internal/nativemode/overlay"
)

// ExitCodeReboot matches reims-vmm's guest-initiated cold-reboot exit status.
const ExitCodeReboot = 10

// GracefulOutcome distinguishes guaranteed not_sent from sent/indeterminate
// ACPI requests so Supervisor never double-injects ACPI and releases the claim
// only when the request never reached the engine.
type GracefulOutcome uint8

const (
	GracefulNotSent GracefulOutcome = iota
	GracefulSentAck
	GracefulIndeterminate
)

var (
	// ErrInvalidTransition indicates a forbidden state machine move.
	ErrInvalidTransition = errors.New("invalid native-mode state transition")
	// ErrBudgetInsufficient indicates host RAM/commit headroom cannot safely host the VM.
	ErrBudgetInsufficient = errors.New("insufficient host RAM/commit headroom for native mode")
	// ErrBrokerLost indicates the RM Broker crashed or stopped responding.
	ErrBrokerLost = errors.New("RM broker disconnected or unresponsive")
	// ErrVMMExitUnconfirmed indicates the VMM process has not been confirmed
	// exited, so host restore/lock release is strictly forbidden.
	ErrVMMExitUnconfirmed = errors.New("VMM exit unconfirmed; refusing to complete host restore")
	// ErrSuspendIndeterminate indicates suspend returned an ambiguous outcome
	// requiring process/lock verification before any retry or cold start.
	ErrSuspendIndeterminate = errors.New("VM suspend outcome indeterminate")
	// ErrRecoveryIncomplete indicates pending WAL items remain unclosed after recovery.
	ErrRecoveryIncomplete = errors.New("native-mode recovery incomplete; pending WAL items remain")
)

// RuntimeLaunchInfo describes a newly launched VMM process after ready handshake.
type RuntimeLaunchInfo struct {
	ProcessSpawned  bool
	SessionGen      uint64
	VMMPID          uint32
	CreateTime100ns int64
	SuspendOption   overlay.SuspendOption
}

// RuntimeExitEvent reports the child VMM process exit code.
type RuntimeExitEvent struct {
	SessionGen uint64
	ExitCode   int
	Err        error
}

// RuntimeAdapter decouples the state machine from concrete VMM/QEMU drivers so
// both real Windows/Linux runtimes and deterministic fault-injection suites
// execute the exact same state machine.
type RuntimeAdapter interface {
	Launch(ctx context.Context, req LaunchRequest) (RuntimeLaunchInfo, error)
	AbortUnready(ctx context.Context) error
	WaitFirstFrame(ctx context.Context, sessionGen uint64) (firstframe.Result, error)
	RequestGracefulShutdown(ctx context.Context, sessionGen uint64) (GracefulOutcome, error)
	WaitGracefulExit(ctx context.Context, sessionGen uint64) (RuntimeExitEvent, error)
	ForceStop(ctx context.Context, sessionGen uint64) error
	Suspend(ctx context.Context, sessionGen uint64, park bool) error
	WaitExit(ctx context.Context, sessionGen uint64) (RuntimeExitEvent, error)
	VerifyStopped(ctx context.Context, sessionGen uint64) (bool, error)
	FocusGuest(ctx context.Context, sessionGen uint64) error
}

// HostOps abstracts host preflight, broker/reclaim, Wails handoff, and recovery.
type HostOps interface {
	CheckNoRunningVMs(ctx context.Context) error
	CheckIndependentSurvival(ctx context.Context) error
	ArmWatchdogAndBroker(ctx context.Context) error
	DetachWailsAndWaitExit(ctx context.Context) error
	ReclaimHost(ctx context.Context, j *journal.SessionJournal) error
	SampleBudget(ctx context.Context) budget.Result
	ApplyBestEffortTuning(ctx context.Context, vmPID uint32, j *journal.SessionJournal) error
	RestoreDesktopFirst(shellWasExplorer bool) error
	RestoreReclaimedHost(ctx context.Context, j *journal.SessionJournal, bypassRM bool) error
	RelaunchWails(ctx context.Context) error
}

// OverlaySink receives synchronous overlay card state transitions.
type OverlaySink interface {
	UpdateSync(state overlay.CardState) error
}

// PromptEvent is delivered to the supervisor while waiting in ActiveGuest,
// ExitPrompt, or PreFrameEscape.
type PromptEvent struct {
	Kind       string // "hotkey" | "control_disconnected" | "broker_lost" | "action" | "vmm_exited"
	SessionGen uint64
	Hotkey     string
	Channel    overlay.HotkeyChannel
	Action     overlay.Action
	ExitCode   int
}

// Config configures one native-mode supervision session.
type Config struct {
	VMName             string
	DriverID           string
	ShellWasExplorer   bool
	AllowUnknownBudget bool
	Store              *journal.Store
	Runtime            RuntimeAdapter
	Host               HostOps
	Overlay            OverlaySink
	Events             <-chan PromptEvent
}

// Supervisor drives the complete v1.5 §4.3 native-mode lifecycle.
type Supervisor struct {
	cfg                Config
	mu                 sync.Mutex
	state              journal.SessionState
	bindingSession     string
	journal            journal.SessionJournal
	sessionLock        *journal.LockHandle
	firstFramePassed   bool
	vmmLaunched        bool
	vmmConfirmedExited bool
	vmmParked          bool
	activeSessionGen   uint64
	acpiClaimedGen     uint64
	controlLost        bool
	pendingAction      *PromptEvent
	overlayDegraded    bool
	overlayErr         error
	saveErr            error
	suspendOpt         overlay.SuspendOption
	hotkeyDedup        *overlay.HotkeyDeduplicator
	history            []journal.SessionState
}

// New constructs a native-mode Supervisor starting in Preflight.
func New(cfg Config) *Supervisor {
	return &Supervisor{
		cfg:         cfg,
		state:       journal.StatePreflight,
		hotkeyDedup: overlay.NewHotkeyDeduplicator(250 * time.Millisecond),
	}
}

// State returns the supervisor's current SessionState.
func (s *Supervisor) State() journal.SessionState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state
}

// History returns a copy of visited SessionStates for audit and testing.
func (s *Supervisor) History() []journal.SessionState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]journal.SessionState(nil), s.history...)
}

func (s *Supervisor) setState(next journal.SessionState, persist bool) error {
	s.mu.Lock()
	s.state = next
	s.journal.State = next
	s.history = append(s.history, next)
	s.mu.Unlock()
	if persist && s.cfg.Store != nil {
		return s.saveJournal(string(next))
	}
	return nil
}

// OverlayError reports display failures independently of host recovery.
func (s *Supervisor) OverlayError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.overlayErr
}

func (s *Supervisor) showOverlaySync(card overlay.CardState) error {
	if s.cfg.Overlay == nil {
		return nil
	}
	if card.SessionGen == 0 {
		card.SessionGen = s.activeSessionGen
	}
	if err := s.cfg.Overlay.UpdateSync(card); err != nil {
		s.mu.Lock()
		s.overlayErr = errors.Join(s.overlayErr, fmt.Errorf("overlay %v in %s: %w", card.Mode, s.state, err))
		s.mu.Unlock()
		if s.runningGuest() {
			s.overlayDegraded = true
		}
		return err
	}
	return nil
}

// Run executes the complete native-mode session from Preflight to Completed
// (or Failed if Preflight rejects admission before mutating host state).
func (s *Supervisor) Run(ctx context.Context) error {
	if s.cfg.Store == nil || s.cfg.Runtime == nil || s.cfg.Host == nil {
		return errors.New("supervisor requires Store, Runtime, and Host")
	}

	// 1. Preflight (fail-closed before mutating any host state).
	if err := s.runPreflight(ctx); err != nil {
		_ = s.setState(journal.StateFailed, false)
		return err
	}

	// 2. Arm Watchdog/Broker -> acquire session_lock -> re-verify journal under lock.
	if err := s.setState(journal.StateBrokerArmed, false); err != nil {
		return err
	}
	if err := s.cfg.Host.ArmWatchdogAndBroker(ctx); err != nil {
		_ = s.setState(journal.StateFailed, false)
		return err
	}

	sessLock, err := s.cfg.Store.TryAcquireSessionLock()
	if err != nil {
		_ = s.setState(journal.StateFailed, false)
		return err
	}
	s.sessionLock = sessLock
	defer func() {
		if s.sessionLock != nil {
			s.sessionLock.Release()
			s.sessionLock = nil
		}
	}()

	// Re-check recovery.lock and existing journal AFTER holding session.lock to
	// eliminate any preflight -> lock-acquire TOCTOU window (P0-3).
	recProbe, err := s.cfg.Store.TryAcquireRecoveryLock()
	if err != nil {
		_ = s.setState(journal.StateFailed, false)
		return err
	}
	existing, exists, loadErr := s.cfg.Store.Load()
	recProbe.Release()
	if loadErr != nil {
		_ = s.setState(journal.StateFailed, false)
		return loadErr
	}
	if exists && existing.NeedsRecovery() {
		_ = s.setState(journal.StateFailed, false)
		return fmt.Errorf("%w: session %s in state %s", journal.ErrIncompleteJournal, existing.SessionID, existing.State)
	}

	s.journal = journal.NewSessionJournal("")
	if helpers, ok := s.cfg.Host.(interface {
		HelperIdentities() (journal.ProcessIdentity, journal.ProcessIdentity)
		BrokerEndpoint() string
	}); ok {
		s.journal.Watchdog, s.journal.RMBroker = helpers.HelperIdentities()
		s.journal.RMBrokerEndpoint = helpers.BrokerEndpoint()
	}
	if err := s.journal.SetCurrentAgentIdentity(); err != nil {
		_ = s.setState(journal.StateFailed, false)
		return err
	}
	s.journal.VM = journal.VMRecord{DriverID: s.cfg.DriverID, Name: s.cfg.VMName}
	s.journal.HostMutations.ShellWasExplorer = s.cfg.ShellWasExplorer
	if err := s.setState(journal.StateJournalLocked, true); err != nil {
		return err
	}

	if err := s.setState(journal.StateOverlayUp, true); err != nil {
		return err
	}
	// Confirm overlay is visibly displayed BEFORE detaching Wails (P1-5).
	if err := s.showOverlaySync(overlay.NewProgressCard("正在进入原生模式", "准备宿主环境…", 15)); err != nil {
		return s.finishRestore(ctx, err)
	}

	if err := s.setState(journal.StateWailsDetached, true); err != nil {
		return err
	}
	s.mu.Lock()
	s.bindingSession = s.journal.SessionID
	s.mu.Unlock()
	if err := s.cfg.Host.DetachWailsAndWaitExit(ctx); err != nil {
		return s.finishRestore(ctx, err)
	}

	// 3. Reclaim host resources. If Broker crashes or reclaim fails, abort and
	// immediately roll back already-closed apps via RestoreHost.
	if err := s.setState(journal.StateReclaimHost, true); err != nil {
		return s.finishRestore(ctx, err)
	}
	if err := s.showOverlaySync(overlay.NewProgressCard("正在释放宿主资源", "安全关闭已选桌面应用…", 35)); err != nil {
		return s.finishRestore(ctx, err)
	}
	if err := s.cfg.Host.ReclaimHost(ctx, &s.journal); err != nil {
		if errors.Is(err, ErrBrokerLost) {
			s.journal.BrokerLost = true
			if saveErr := s.cfg.Store.Save(&s.journal); saveErr != nil {
				err = errors.Join(err, saveErr)
			}
		}
		return s.finishRestore(ctx, err)
	}

	// 4. Launch/cold-reboot loop (supports guest ExitCodeReboot == 10).
	for {
		action, err := s.runRuntimeCycle(ctx)
		if s.overlayDegraded || (s.saveErr != nil && s.runningGuest()) {
			// Returning would close the caller's kill-on-close RuntimeJob.
			// Even cancellation must wait for positive exit confirmation.
			s.superviseWithoutOverlay(ctx)
			if s.overlayDegraded {
				err = nil
			}
			return s.finishRestore(context.WithoutCancel(ctx), err)
		}
		if err != nil {
			return s.finishRestore(ctx, err)
		}
		if action == "reboot" {
			continue
		}
		break
	}
	return s.finishRestore(ctx, nil)
}

func (s *Supervisor) runPreflight(ctx context.Context) error {
	_ = s.setState(journal.StatePreflight, false)
	if err := s.cfg.Store.CheckPreflightClean(); err != nil {
		return err
	}
	if err := s.cfg.Host.CheckNoRunningVMs(ctx); err != nil {
		return err
	}
	if err := s.cfg.Host.CheckIndependentSurvival(ctx); err != nil {
		return err
	}
	res := s.cfg.Host.SampleBudget(ctx)
	if res.Status == budget.StatusInsufficient {
		return fmt.Errorf("%w: safe=%d MiB < requested=%d MiB (%s)",
			ErrBudgetInsufficient, res.SafeGuestRAMMiB, res.RequestedGuestRAM, res.Bottleneck)
	}
	if res.Status == budget.StatusUnknown && !s.cfg.AllowUnknownBudget {
		return fmt.Errorf("%w: host memory budget is unknown", ErrBudgetInsufficient)
	}
	return nil
}

func (s *Supervisor) runRuntimeCycle(ctx context.Context) (string, error) {
	s.journal.VM.SessionGen, s.journal.VM.VMMPID, s.journal.VM.CreateTime100ns = 0, 0, 0
	if err := s.setState(journal.StateLaunchRuntime, true); err != nil {
		return "", err
	}
	if err := s.showOverlaySync(overlay.NewProgressCard("正在启动虚拟机", "重新核验内存预算并启动运行时…", 60)); err != nil {
		return "", err
	}

	postReclaim := s.cfg.Host.SampleBudget(ctx)
	if postReclaim.Status == budget.StatusInsufficient {
		return "", fmt.Errorf("%w (post-reclaim): safe=%d MiB < requested=%d MiB",
			ErrBudgetInsufficient, postReclaim.SafeGuestRAMMiB, postReclaim.RequestedGuestRAM)
	}

	// Reset per-launch state strictly on every new LaunchRuntime (including exit code 10 reboot).
	// Do NOT mark vmmLaunched=true until a child process has actually been spawned (P1-2).
	s.firstFramePassed = false
	s.vmmLaunched = false
	s.vmmConfirmedExited = false
	s.vmmParked = false
	s.controlLost = false
	s.pendingAction = nil
	s.acpiClaimedGen = 0

	info, err := s.cfg.Runtime.Launch(ctx, LaunchRequest{OnSpawned: func(pid uint32, ct int64) error {
		if pid == 0 || ct <= 0 {
			return errors.New("unverified VMM spawn identity")
		}
		s.journal.VM.VMMPID, s.journal.VM.CreateTime100ns = pid, ct
		return s.cfg.Store.Save(&s.journal)
	}})
	if err != nil {
		if !info.ProcessSpawned && info.SessionGen == 0 && info.VMMPID == 0 {
			// Failed before spawning any OS process (e.g. arg validation,
			// unsupported --load-state, or binary launch failure): no VMM to abort/wait.
			return "", err
		}
		// Pre-ready failure/timeout AFTER process spawn: ALWAYS mark launched
		// and persist spawned VMM identity BEFORE AbortUnready + WaitExit!
		s.vmmLaunched = true
		s.activeSessionGen = info.SessionGen
		if info.SessionGen > 0 || info.VMMPID > 0 {
			s.journal.VM.SessionGen = info.SessionGen
			s.journal.VM.VMMPID = info.VMMPID
			s.journal.VM.CreateTime100ns = info.CreateTime100ns
			if saveErr := s.cfg.Store.Save(&s.journal); saveErr != nil {
				err = errors.Join(err, saveErr)
			}
		}
		abortErr := s.cfg.Runtime.AbortUnready(ctx)
		if stErr := s.setState(journal.StateWaitVMMExit, true); stErr != nil {
			err = errors.Join(err, stErr)
		}
		_, waitErr := s.cfg.Runtime.WaitExit(ctx, info.SessionGen)
		if waitErr == nil {
			s.vmmConfirmedExited = true
		} else {
			err = errors.Join(err, abortErr, waitErr)
		}
		return "", err
	}

	s.vmmLaunched = true

	s.activeSessionGen = info.SessionGen
	s.suspendOpt = info.SuspendOption
	s.journal.VM.SessionGen = info.SessionGen
	s.journal.VM.VMMPID = info.VMMPID
	s.journal.VM.CreateTime100ns = info.CreateTime100ns
	if saveErr := s.saveJournal("runtime ready"); saveErr != nil {
		return "", saveErr
	}

	_ = s.cfg.Host.ApplyBestEffortTuning(ctx, info.VMMPID, &s.journal)

	// Enter WaitFirstFrame gate.
	for {
		if err := s.setState(journal.StateWaitFirstFrame, true); err != nil {
			return "", err
		}
		if err := s.showOverlaySync(overlay.NewProgressCard("等待客体首帧呈现", "保持软件遮罩直至真实首帧确认…", 85)); err != nil {
			return "", err
		}

		_, err := s.cfg.Runtime.WaitFirstFrame(ctx, s.activeSessionGen)
		if err == nil {
			s.firstFramePassed = true
			if err := s.showOverlaySync(overlay.CardState{Mode: overlay.ModeHidden}); err != nil {
				return "", err
			}
			break
		}
		if errors.Is(err, firstframe.ErrDisconnected) {
			s.controlLost = true
		}
		decision, escErr := s.runPreFrameEscape(ctx, err.Error())
		if escErr != nil {
			return "", escErr
		}
		if decision == "continue_wait" {
			continue
		}
		return decision, nil
	}

	return s.runActiveGuest(ctx)
}

func (s *Supervisor) handleSharedEvent(ctx context.Context, ev PromptEvent) (handled bool, res string, err error) {
	switch ev.Kind {
	case "control_disconnected":
		if ev.SessionGen == 0 || ev.SessionGen != s.activeSessionGen || s.controlLost {
			return true, "", nil
		}
		s.controlLost = true
		// Wake the current menu loop so it immediately redraws with force confirmation.
		return false, "", nil
	case "broker_lost":
		if s.journal.BrokerLost {
			return true, "", nil
		}
		s.journal.BrokerLost = true
		return true, "", s.saveJournal("broker loss")
	case "vmm_exited":
		if ev.SessionGen != s.activeSessionGen {
			return true, "", nil
		}
		r, e := s.finishWaitVMMExit(ctx, ev.ExitCode)
		return true, r, e
	default:
		return false, "", nil
	}
}

// pollNonSharedEvent reads events until one is not handled by handleSharedEvent,
// or until VMM exit / error terminates the loop.
func (s *Supervisor) pollNonSharedEvent(ctx context.Context) (ev PromptEvent, terminalRes string, err error) {
	for {
		e, ok := s.nextEvent(ctx)
		if !ok {
			return PromptEvent{}, "", s.handleUnexpectedEventStop(ctx)
		}
		if handled, res, hErr := s.handleSharedEvent(ctx, e); handled {
			if hErr != nil || res != "" {
				return PromptEvent{}, res, hErr
			}
			continue
		}
		return e, "", nil
	}
}

// menuEvent returns a disconnect to the caller for immediate redraw. Ignore
// stale actions without re-persisting the current state on every keystroke.
func (s *Supervisor) menuEvent(ctx context.Context, card overlay.CardState) (PromptEvent, string, error) {
	if err := s.showOverlaySync(card); err != nil {
		return PromptEvent{}, "", err
	}
	for {
		ev, res, err := s.pollNonSharedEvent(ctx)
		if err != nil || res != "" || ev.Kind == "control_disconnected" || (ev.Kind == "action" && (ev.SessionGen == 0 || ev.SessionGen == s.activeSessionGen)) {
			return ev, res, err
		}
	}
}

func (s *Supervisor) runPreFrameEscape(ctx context.Context, reason string) (string, error) {
	for {
		if err := s.setState(journal.StatePreFrameEscape, true); err != nil {
			return "", err
		}
		allowForce := s.controlLost || s.acpiClaimedGen == s.activeSessionGen
		ev, res, err := s.menuEvent(ctx, overlay.NewPreFrameEscapeCard(s.cfg.VMName, reason, allowForce))
		if err != nil || res != "" {
			return res, err
		}
		if ev.Kind != "action" {
			continue
		}
		if ev.Action == overlay.ActionContinueWait || ev.Action == overlay.ActionCancel {
			return "continue_wait", nil
		}
		if res, err := s.dispatchShutdownOrForce(ctx, ev, allowForce); err != nil || res != "" {
			return res, err
		}
	}
}

func (s *Supervisor) runActiveGuest(ctx context.Context) (string, error) {
	if err := s.setState(journal.StateActiveGuest, true); err != nil {
		return "", err
	}
	for {
		ev, res, err := s.pollNonSharedEvent(ctx)
		if err != nil || res != "" {
			return res, err
		}
		openPrompt := false
		switch ev.Kind {
		case "control_disconnected":
			openPrompt = true
		case "hotkey":
			openPrompt = s.hotkeyDedup.Accept(s.activeSessionGen, ev.SessionGen, ev.Hotkey, ev.Channel)
		}
		if openPrompt {
			res, err := s.runExitPrompt(ctx)
			if err != nil || res != "resume" {
				return res, err
			}
			if err := s.setState(journal.StateActiveGuest, true); err != nil {
				return "", err
			}
		}
	}
}

func (s *Supervisor) runExitPrompt(ctx context.Context) (string, error) {
	for {
		if err := s.setState(journal.StateExitPrompt, true); err != nil {
			return "", err
		}
		allowForce := s.acpiClaimedGen == s.activeSessionGen || s.controlLost
		card := overlay.NewExitPromptCard(s.cfg.VMName, s.suspendOpt)
		if allowForce {
			card = overlay.NewForceConfirmCard(s.cfg.VMName, "优雅关机未完成或控制面已断开，可继续等待或确认强停")
		}
		ev, res, err := s.menuEvent(ctx, card)
		if err != nil || res != "" {
			return res, err
		}
		if ev.Kind != "action" {
			continue
		}
		switch ev.Action {
		case overlay.ActionCancel:
			if !s.firstFramePassed {
				return "", ErrInvalidTransition
			}
			if err := s.showOverlaySync(overlay.CardState{Mode: overlay.ModeHidden}); err != nil {
				return "", err
			}
			_ = s.cfg.Runtime.FocusGuest(ctx, s.activeSessionGen)
			return "resume", nil
		case overlay.ActionContinueWait:
			if s.acpiClaimedGen == s.activeSessionGen {
				if res, err := s.runShuttingDown(ctx); err != nil || res != "" {
					return res, err
				}
			}
		case overlay.ActionShutdown, overlay.ActionForceStop:
			if res, err := s.dispatchShutdownOrForce(ctx, ev, allowForce); err != nil || res != "" {
				return res, err
			}
		case overlay.ActionSuspend, overlay.ActionPark:
			if res, err := s.handleSuspendAction(ctx, ev.Action == overlay.ActionPark); err != nil || res != "" {
				return res, err
			}
		}
	}
}

func (s *Supervisor) handleSuspendAction(ctx context.Context, isPark bool) (string, error) {
	if (!isPark && !s.suspendOpt.PersistentSupported) || (isPark && !s.suspendOpt.ParkSupported) {
		return "", nil
	}
	if err := s.setState(journal.StateSuspending, true); err != nil {
		return "", err
	}
	if err := s.showOverlaySync(overlay.NewProgressCard("正在挂起虚拟机", "保存状态并确认落盘…", 50)); err != nil {
		return "", err
	}
	if err := s.cfg.Runtime.Suspend(ctx, s.activeSessionGen, isPark); err != nil {
		if errors.Is(err, ErrSuspendIndeterminate) {
			stopped, vErr := s.cfg.Runtime.VerifyStopped(ctx, s.activeSessionGen)
			if vErr != nil {
				// Fail closed: never allow blind retry when VMM/lock state is unknown!
				return "", fmt.Errorf("%w: verify stopped failed: %v", ErrSuspendIndeterminate, vErr)
			}
			if stopped {
				return s.finishWaitVMMExit(ctx, 0)
			}
		}
		return "", nil
	}
	if isPark {
		s.vmmParked = true
		return "parked", nil
	}
	return s.finishWaitVMMExit(ctx, 0)
}

func (s *Supervisor) handleUnexpectedEventStop(ctx context.Context) error {
	if s.runningGuest() {
		stopped, err := s.cfg.Runtime.VerifyStopped(ctx, s.activeSessionGen)
		if err == nil && stopped {
			s.vmmConfirmedExited = true
		} else {
			return fmt.Errorf("%w: event stream ended while VMM may still be running", ErrVMMExitUnconfirmed)
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return errors.New("supervisor event channel closed unexpectedly")
}

func (s *Supervisor) finishRestore(ctx context.Context, runErr error) error {
	runErr = errors.Join(runErr, s.saveErr)
	// P0-1: NEVER complete host restore or release session ownership while a
	// launched non-parked VMM has not been confirmed exited!
	if s.runningGuest() {
		stopped, err := s.cfg.Runtime.VerifyStopped(ctx, s.activeSessionGen)
		if err != nil || !stopped {
			return errors.Join(runErr, ErrVMMExitUnconfirmed)
		}
		s.vmmConfirmedExited = true
	}

	// P0-3: Must own recovery_lock exclusively before mutating host recovery state.
	ctx = context.WithoutCancel(ctx)
	recLock, lockErr := s.cfg.Store.TryAcquireRecoveryLock()
	if lockErr != nil {
		return errors.Join(runErr, fmt.Errorf("acquire recovery_lock: %w", lockErr))
	}
	defer recLock.Release()

	if err := s.setState(journal.StateRestoreHost, true); err != nil {
		return errors.Join(runErr, err)
	}
	_ = s.showOverlaySync(overlay.NewProgressCard("正在恢复宿主机桌面", "优先恢复桌面交互并还原已关闭应用…", 80))

	s.journal.BeginRecovery("agent", journal.NowFileTime100ns())
	if err := s.cfg.Store.Save(&s.journal); err != nil {
		return errors.Join(runErr, fmt.Errorf("persist agent recovery header: %w", err))
	}

	// Priority 1: Desktop interactivity MUST NEVER depend on RM or Wails.
	desktopErr := s.cfg.Host.RestoreDesktopFirst(s.journal.HostMutations.ShellWasExplorer)
	hideErr := s.showOverlaySync(overlay.CardState{Mode: overlay.ModeHidden})

	// Priority 2: Restore reclaimed host apps & attributes (bypassing RM if broker lost).
	var brokerSaveErr error
	restoreErr := s.cfg.Host.RestoreReclaimedHost(ctx, &s.journal, s.journal.BrokerLost)
	if errors.Is(restoreErr, ErrBrokerLost) {
		s.journal.BrokerLost = true
		brokerSaveErr = s.cfg.Store.Save(&s.journal)
		restoreErr = s.cfg.Host.RestoreReclaimedHost(ctx, &s.journal, true)
	}

	// Priority 3: Relaunch Wails (bounded failure NEVER blocks desktop availability).
	if err := s.setState(journal.StateRelaunchWails, true); err != nil {
		return errors.Join(runErr, desktopErr, brokerSaveErr, restoreErr, err)
	}
	relaunchErr := s.cfg.Host.RelaunchWails(ctx)
	if relaunchErr != nil {
		relaunchErr = fmt.Errorf("desktop relaunch: %w", relaunchErr)
	}
	if hideErr != nil {
		_ = s.showOverlaySync(overlay.CardState{Mode: overlay.ModeHidden})
	}

	if desktopErr == nil && brokerSaveErr == nil && restoreErr == nil && !s.journal.HasPendingItems() {
		if err := s.setState(journal.StateCompleted, true); err != nil {
			return errors.Join(runErr, relaunchErr, fmt.Errorf("persist completed journal: %w", err))
		}
	} else if desktopErr == nil && brokerSaveErr == nil && restoreErr == nil && s.journal.HasPendingItems() {
		restoreErr = ErrRecoveryIncomplete
	}
	return errors.Join(runErr, desktopErr, brokerSaveErr, restoreErr, relaunchErr)
}

func (s *Supervisor) nextEvent(ctx context.Context) (PromptEvent, bool) {
	if s.pendingAction != nil {
		ev := *s.pendingAction
		s.pendingAction = nil
		return ev, true
	}
	if s.cfg.Events == nil {
		return PromptEvent{}, false
	}
	select {
	case ev, ok := <-s.cfg.Events:
		return ev, ok
	case <-ctx.Done():
		return PromptEvent{}, false
	}
}
