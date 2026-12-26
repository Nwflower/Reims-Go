package runner

import (
	"context"
	"errors"
	"image"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/macos/autoinstall/hostclient"
	"github.com/Nwflower/reims-go/internal/macos/autoinstall/ocr"
	"github.com/Nwflower/reims-go/internal/macos/autoinstall/rules"
	"github.com/Nwflower/reims-go/internal/macos/autoinstall/vision"
	"github.com/Nwflower/reims-go/pkg/pluginsdk"
)

// Options tunes runner polling intervals (short in unit tests, steady in production).
type Options struct {
	PollInterval   time.Duration
	Stage3Interval time.Duration
	PostActionWait time.Duration
	Watchdog       WatchdogConfig
	NowFunc        func() time.Time
	SleepFunc      func(context.Context, time.Duration) error
	DisableSleep   bool // Legacy shorthand for a zero-delay SleepFunc.
}

func defaultOptions() Options {
	return Options{
		PollInterval:   1500 * time.Millisecond,
		Stage3Interval: 15 * time.Second,
		PostActionWait: 1200 * time.Millisecond,
		Watchdog:       defaultWatchdogConfig(),
		NowFunc:        time.Now,
	}
}

// RunStatusView is the read-only snapshot returned by `autoinstall/status`.
type RunStatusView struct {
	VM                   string   `json:"vm"`
	Stage                string   `json:"stage"`
	Status               string   `json:"status"`
	Message              string   `json:"message,omitempty"`
	PauseReason          string   `json:"pause_reason,omitempty"`
	UnknownPageSummary   string   `json:"unknown_page_summary,omitempty"`
	MatchedRules         []string `json:"matched_rules,omitempty"`
	FinishInstallDone    bool     `json:"finish_install_done,omitempty"`
	SaveUnlockCredential bool     `json:"save_unlock_credential,omitempty"`
	StartedAt            string   `json:"started_at,omitempty"`
	UpdatedAt            string   `json:"updated_at,omitempty"`
}

// Runner executes the Stage 0–6 offline macOS unattended install state machine
// for one VM, supporting safe pauses, user takeover, checkpointing, and resume.
type Runner struct {
	host    hostclient.HostAPI
	locator vision.VisualLocator
	rules   *rules.Engine
	dataDir string
	cfg     RunConfig
	opts    Options

	mu                    sync.Mutex
	cp                    Checkpoint
	cpSeq                 uint64
	saveMu                sync.Mutex
	savedSeq              uint64
	inheritedRunningStage bool
	terminalNotReadyPolls int
	resumeCh              chan struct{}
	cancel                context.CancelFunc
	started               bool
	stopped               bool
	onDone                func()
	doneOnce              sync.Once
	done                  chan struct{}
}

const staleRunningCheckpointTTL = 2 * time.Hour

// New creates a Runner initialized with a pre-opened VisualLocator and rules.Engine.
func New(host hostclient.HostAPI, locator vision.VisualLocator, ruleEngine *rules.Engine, dataDir string, cfg RunConfig, opts Options) (*Runner, error) {
	if err := ValidateConfig(&cfg); err != nil {
		return nil, err
	}
	def := defaultOptions()
	if opts.PollInterval <= 0 {
		opts.PollInterval = def.PollInterval
	}
	if opts.Stage3Interval <= 0 {
		opts.Stage3Interval = def.Stage3Interval
	}
	if opts.PostActionWait <= 0 {
		opts.PostActionWait = def.PostActionWait
	}
	if opts.NowFunc == nil {
		opts.NowFunc = def.NowFunc
	}
	if opts.SleepFunc == nil {
		opts.SleepFunc = sleepContext
		if opts.DisableSleep {
			opts.SleepFunc = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
		}
	}
	now := opts.NowFunc().UTC()
	cp := Checkpoint{
		Version:   1,
		VM:        cfg.VM,
		Stage:     StagePreflight,
		Status:    StatusRunning,
		Config:    cfg,
		StartedAt: now,
		UpdatedAt: now,
	}
	inheritedRunning := false
	if prev, ok := LoadCheckpoint(dataDir, cfg.VM); ok && prev.Stage != "" {
		switch prev.Status {
		case StatusPausedForUser:
			cp.Stage = prev.Stage
			cp.FinishInstallDone = prev.FinishInstallDone
			cp.ProvisionFallbackNeeded = prev.ProvisionFallbackNeeded
			cp.MatchedRules = prev.MatchedRules
		case StatusRunning:
			// Only inherit an interrupted StatusRunning stage if the checkpoint is
			// recent; stale crash remnants fall back to StageBootRecovery so screen
			// recognition re-orients safely.
			if prev.UpdatedAt.IsZero() || now.Sub(prev.UpdatedAt) <= staleRunningCheckpointTTL {
				cp.Stage = prev.Stage
				inheritedRunning = true
			} else {
				cp.Stage = StageBootRecovery
			}
			cp.FinishInstallDone = prev.FinishInstallDone
			cp.ProvisionFallbackNeeded = prev.ProvisionFallbackNeeded
			cp.MatchedRules = prev.MatchedRules
		}
	}
	return &Runner{
		host:                  host,
		locator:               locator,
		rules:                 ruleEngine,
		dataDir:               dataDir,
		cfg:                   cfg,
		opts:                  opts,
		cp:                    cp,
		inheritedRunningStage: inheritedRunning,
		resumeCh:              make(chan struct{}, 1),
		done:                  make(chan struct{}),
	}, nil
}

// SetOnDone registers a cleanup callback invoked synchronously right before
// Wait() unblocks (used by Service to close OCR handles before StopAll returns).
func (r *Runner) SetOnDone(fn func()) {
	r.mu.Lock()
	r.onDone = fn
	r.mu.Unlock()
}

func (r *Runner) finishDone() {
	r.doneOnce.Do(func() {
		r.mu.Lock()
		fn := r.onDone
		r.onDone = nil
		r.mu.Unlock()
		if fn != nil {
			fn()
		}
		close(r.done)
	})
}

// Start launches the Stage 0–6 state machine in a background goroutine.
func (r *Runner) Start(parent context.Context) {
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	r.mu.Lock()
	if r.started {
		r.mu.Unlock()
		cancel()
		return
	}
	r.started = true
	if r.stopped {
		r.mu.Unlock()
		cancel()
		r.finishDone()
		return
	}
	r.cancel = cancel
	r.mu.Unlock()
	go func() {
		defer r.finishDone()
		defer cancel()
		r.run(ctx)
	}()
}

// Wait blocks until the runner finishes, pauses permanently, or is stopped.
func (r *Runner) Wait() { <-r.done }

// Status returns a read-only view of the runner's current progress.
func (r *Runner) Status() RunStatusView {
	r.mu.Lock()
	defer r.mu.Unlock()
	return RunStatusView{
		VM:                   r.cp.VM,
		Stage:                r.cp.Stage,
		Status:               r.cp.Status,
		Message:              r.cp.Message,
		PauseReason:          r.cp.PauseReason,
		UnknownPageSummary:   r.cp.UnknownPageSummary,
		MatchedRules:         append([]string(nil), r.cp.MatchedRules...),
		FinishInstallDone:    r.cp.FinishInstallDone,
		SaveUnlockCredential: r.cp.Config.SaveUnlockCredential,
		StartedAt:            r.cp.StartedAt.Format(time.RFC3339),
		UpdatedAt:            r.cp.UpdatedAt.Format(time.RFC3339),
	}
}

func (r *Runner) setState(ctx context.Context, stage, status, message, pauseReason string) {
	r.mu.Lock()
	// A progress update can race a host pause after the last control check.
	// Remember completed stage transitions, but only Resume may lift a pause.
	if status == StatusRunning {
		if r.stopped {
			r.mu.Unlock()
			return
		}
		if r.cp.Status == StatusPausedForUser {
			status, message, pauseReason = r.cp.Status, r.cp.Message, r.cp.PauseReason
		}
	}
	if stage != "" {
		r.cp.Stage = stage
	}
	if status != "" {
		r.cp.Status = status
	}
	r.cp.Message = message
	r.cp.PauseReason = pauseReason
	r.cp.UpdatedAt = r.opts.NowFunc().UTC()
	seq, snap := r.snapshotCheckpointLocked()
	paused := r.cp.Status == StatusPausedForUser
	curStage := r.cp.Stage
	curStatus := r.cp.Status
	r.mu.Unlock()

	r.persistCheckpoint(seq, snap)

	sessionStage := curStage
	if r.cfg.IsRecoveryOnly() && curStage == StageSetupAssistant && curStatus != StatusCompleted {
		sessionStage = "stage5_wait_reboot"
	}
	_ = r.host.UpdateSession(ctx, pluginsdk.SessionUpdateRequest{
		VM:            r.cfg.VM,
		Stage:         sessionStage,
		Status:        curStatus,
		Message:       message,
		PausedForUser: &paused,
	})
}

func (r *Runner) recordRule(ruleID string) {
	r.mu.Lock()
	r.cp.MatchedRules = append(r.cp.MatchedRules, ruleID)
	seq, snap := r.snapshotCheckpointLocked()
	r.mu.Unlock()
	r.persistCheckpoint(seq, snap)
}

func (r *Runner) sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 || ctx.Err() != nil {
		return ctx.Err()
	}
	return r.opts.SleepFunc(ctx, d)
}

func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (r *Runner) run(ctx context.Context) {
	wd := NewWatchdog(r.opts.Watchdog, r.opts.NowFunc())

	// Stage 0: Open visible host session with input-lock policy and confirmation.
	// Preserve a resumed checkpoint stage or an early user pause if already set.
	initialStage := r.currentStage()
	if initialStage == "" {
		initialStage = StagePreflight
	}
	if !r.isPaused() {
		r.setState(ctx, initialStage, StatusRunning, "Requesting host session and installation authorization", "")
	}
	defer func() {
		_ = r.host.EndSession(context.Background(), r.cfg.VM)
	}()
	if err := r.host.BeginSession(ctx, pluginsdk.SessionBeginRequest{
		VM:                        r.cfg.VM,
		Label:                     "macOS Auto-Install",
		Stage:                     initialStage,
		TakeoverPolicy:            "lock",
		RequestProtectedPhaseAuth: true,
		PreferUntilPhaseExit:      true,
	}); err != nil {
		reason := "session_begin_failed"
		if isPermissionDeniedError(err) {
			if strings.Contains(strings.ToLower(err.Error()), "confirmation_denied") {
				reason = "confirmation_denied"
			} else {
				reason = "permission_denied"
			}
		}
		r.fail(ctx, reason, err.Error())
		return
	}

	// If this run inherited an interrupted StatusRunning stage in Recovery while
	// telemetry already reports the VM in normal phase, re-orient safely instead
	// of sending Recovery hotkeys or terminal commands.
	if r.inheritedRunningStage {
		cur := r.currentStage()
		if cur == StageOfflineTerminal || cur == StageInstallWait {
			if tel, tErr := r.host.Telemetry(ctx, r.cfg.VM); tErr == nil && strings.EqualFold(strings.TrimSpace(tel.Phase), "normal") {
				nextStage := StageBootRecovery
				if r.isFinishInstallDone() {
					nextStage = StageSetupAssistant
				}
				r.setState(ctx, nextStage, StatusRunning, "Re-orienting after interrupted run", "")
			}
		}
	}

	for {
		if ctx.Err() != nil {
			r.markCanceledIfActive()
			return
		}
		if r.isPaused() {
			if err := r.waitResumeOnly(ctx); err != nil {
				return
			}
			continue
		}

		stage := r.currentStage()
		var err error
		switch stage {
		case StagePreflight, StageBootRecovery:
			err = r.stepBootRecovery(ctx, wd)
		case StageOfflineTerminal:
			err = r.stepOfflineTerminal(ctx, wd)
		case StageInstallWait:
			err = r.stepInstallWait(ctx, wd)
		case StageFinishInstall:
			err = r.stepFinishInstall(ctx, wd)
		case StageSetupAssistant:
			err = r.stepSetupAssistant(ctx, wd)
		case StageDesktopReady:
			err = r.stepDesktopReady(ctx)
		default:
			r.setState(ctx, StageBootRecovery, StatusRunning, "Waiting for macOS Recovery", "")
		}

		if err == nil && r.currentStatus() == StatusCompleted {
			return
		}
		if err != nil {
			if errors.Is(err, context.Canceled) {
				r.markCanceledIfActive()
				return
			}
			if strings.Contains(err.Error(), "session_paused") {
				r.PauseByUser("user_paused")
				if wErr := r.waitResumeOnly(ctx); wErr != nil {
					return
				}
				continue
			}
			if strings.Contains(err.Error(), "user_takeover") {
				if pErr := r.pauseAndWaitResume(ctx, "user_takeover", "Paused after user input takeover; click Resume to continue", ""); pErr != nil {
					return
				}
				continue
			}
			if isPermissionDeniedError(err) {
				r.fail(ctx, "permission_denied", err.Error())
				return
			}
			r.fail(ctx, "stage_error", err.Error())
			return
		}
	}
}

func (r *Runner) currentStage() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cp.Stage
}

func (r *Runner) currentStatus() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cp.Status
}

func (r *Runner) captureFull(ctx context.Context) (image.Image, hostclient.ScreenshotMeta, error) {
	zero := 0
	return r.host.Screenshot(ctx, pluginsdk.ScreenshotRequest{
		VM:      r.cfg.VM,
		Format:  "png",
		MaxEdge: &zero,
	})
}

func (r *Runner) clickPoint(ctx context.Context, pt image.Point, w, h int) error {
	if err := r.host.PointerMove(ctx, r.cfg.VM, pt.X, pt.Y, w, h); err != nil {
		return err
	}
	return r.host.PointerClick(ctx, r.cfg.VM, "left")
}

func (r *Runner) clickOnImage(ctx context.Context, img image.Image, pt image.Point) error {
	b := img.Bounds()
	return r.clickPoint(ctx, pt, b.Dx(), b.Dy())
}

// ProbeOCR exposes Stage 0 OCR language pack probing for preflight RPCs.
func ProbeOCR(guestLang, dataDir, preferredBackend string) ocr.ProbeReport {
	return ocr.Probe(guestLang, dataDir, preferredBackend)
}
