package runner

import (
	"context"
	"strings"

	"github.com/Nwflower/reims-go/pkg/pluginsdk"
)

func (r *Runner) snapshotCheckpointLocked() (uint64, Checkpoint) {
	r.cpSeq++
	return r.cpSeq, cloneCheckpoint(r.cp)
}

func (r *Runner) persistCheckpoint(seq uint64, snap Checkpoint) {
	r.saveMu.Lock()
	defer r.saveMu.Unlock()
	if seq < r.savedSeq {
		return
	}
	if saveCheckpoint(r.dataDir, snap) == nil {
		r.savedSeq = seq
	}
}

// Resume unblocks a runner sitting in paused_for_user.
func (r *Runner) Resume() {
	var (
		seq  uint64
		snap Checkpoint
		save bool
	)
	r.mu.Lock()
	if r.cp.Status == StatusPausedForUser {
		r.cp.Status = StatusRunning
		r.cp.PauseReason = ""
		seq, snap = r.snapshotCheckpointLocked()
		save = true
		select {
		case r.resumeCh <- struct{}{}:
		default:
		}
	}
	r.mu.Unlock()
	if save {
		r.persistCheckpoint(seq, snap)
	}
}

// PauseByUser transitions an active runner cleanly into paused_for_user when
// the user clicks Pause on the host HUD or VM detail page.
func (r *Runner) PauseByUser(reason string) {
	if strings.TrimSpace(reason) == "" {
		reason = "user_paused"
	}
	var (
		seq  uint64
		snap Checkpoint
		save bool
	)
	r.mu.Lock()
	if r.cp.Status == StatusRunning {
		r.cp.Status = StatusPausedForUser
		r.cp.PauseReason = reason
		r.cp.Message = "Paused by user; click Resume to continue"
		// Drain any stale resume token so the new pause cannot be skipped.
		select {
		case <-r.resumeCh:
		default:
		}
		seq, snap = r.snapshotCheckpointLocked()
		save = true
	}
	r.mu.Unlock()
	if save {
		r.persistCheckpoint(seq, snap)
	}
}

// NotifyTakeover transitions an active runner cleanly into paused_for_user.
func (r *Runner) NotifyTakeover(reason string) {
	var (
		seq  uint64
		snap Checkpoint
		save bool
	)
	r.mu.Lock()
	if r.cp.Status == StatusRunning {
		r.cp.Status = StatusPausedForUser
		r.cp.PauseReason = "user_takeover:" + reason
		r.cp.Message = "Paused after physical keyboard/mouse takeover; click Resume to continue"
		select {
		case <-r.resumeCh:
		default:
		}
		seq, snap = r.snapshotCheckpointLocked()
		save = true
	}
	r.mu.Unlock()
	if save {
		r.persistCheckpoint(seq, snap)
	}
}

// Stop cancels the runner immediately.
func (r *Runner) Stop() {
	r.StopWithOutcome(StatusStopped, "", "Stopped by user")
}

// StopWithOutcome transitions an active runner to a terminal status (such as
// StatusFailed when host permission is denied) and cancels execution right away.
func (r *Runner) StopWithOutcome(status, pauseReason, message string) {
	if strings.TrimSpace(status) == "" {
		status = StatusStopped
	}
	var (
		seq  uint64
		snap Checkpoint
		save bool
	)
	r.mu.Lock()
	r.stopped = true
	cancel := r.cancel
	started := r.started
	if r.cp.Status == StatusRunning || r.cp.Status == StatusPausedForUser {
		r.cp.Status = status
		r.cp.PauseReason = strings.TrimSpace(pauseReason)
		if strings.TrimSpace(message) != "" {
			r.cp.Message = strings.TrimSpace(message)
		}
		seq, snap = r.snapshotCheckpointLocked()
		save = true
	}
	r.mu.Unlock()
	if save {
		r.persistCheckpoint(seq, snap)
	}
	if cancel != nil {
		cancel()
	} else if !started {
		r.finishDone()
	}
}

func (r *Runner) markCanceledIfActive() {
	r.mu.Lock()
	active := r.cp.Status == StatusRunning || r.cp.Status == StatusPausedForUser
	r.mu.Unlock()
	if active {
		r.setState(context.Background(), "", StatusStopped, "Stopped", "")
	}
}

func isPermissionDeniedError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, needle := range []string{
		"confirmation_denied",
		"permission_denied",
		"not_authorized",
		"requires high-risk permission approval",
		"requires permission approval",
		"lacks permission",
		"has not approved high-risk permission",
	} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}

func (r *Runner) pauseAndWaitResume(ctx context.Context, reason, message, rawScreenText string) error {
	r.mu.Lock()
	if r.stopped || ctx.Err() != nil {
		r.mu.Unlock()
		return context.Canceled
	}
	if rawScreenText != "" {
		r.cp.UnknownPageSummary = RedactDiagnosticText(rawScreenText, r.cfg)
	}
	r.cp.Status = StatusPausedForUser
	r.cp.Message = message
	r.cp.PauseReason = reason
	r.cp.UpdatedAt = r.opts.NowFunc().UTC()
	// Drain any stale buffered resume signal before blocking on this pause so an
	// earlier Pause+Resume cycle can never bypass a safety or unknown-page stop.
	select {
	case <-r.resumeCh:
	default:
	}
	seq, snap := r.snapshotCheckpointLocked()
	curStage := r.cp.Stage
	r.mu.Unlock()

	r.persistCheckpoint(seq, snap)

	paused := true
	sessionStage := curStage
	if r.cfg.IsRecoveryOnly() && curStage == StageSetupAssistant {
		sessionStage = "stage5_wait_reboot"
	}
	_ = r.host.UpdateSession(ctx, pluginsdk.SessionUpdateRequest{
		VM:            r.cfg.VM,
		Stage:         sessionStage,
		Status:        StatusPausedForUser,
		Message:       message,
		PausedForUser: &paused,
	})
	_ = r.host.Notify(ctx, "macOS Auto-Install Paused", message)

	return r.waitResumeOnly(ctx)
}

func (r *Runner) isPaused() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cp.Status == StatusPausedForUser
}

func (r *Runner) waitIfPaused(ctx context.Context) error {
	if !r.isPaused() {
		return nil
	}
	return r.waitResumeOnly(ctx)
}

func (r *Runner) waitResumeOnly(ctx context.Context) error {
	for {
		r.mu.Lock()
		st := r.cp.Status
		stopped := r.stopped
		r.mu.Unlock()
		if stopped || ctx.Err() != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return context.Canceled
		}
		if st != StatusPausedForUser {
			if st != StatusRunning {
				return context.Canceled
			}
			r.setState(ctx, "", StatusRunning, "Resuming auto-install...", "")
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-r.resumeCh:
		}
	}
}

func (r *Runner) fail(ctx context.Context, reason, msg string) {
	r.mu.Lock()
	alreadyDenied := r.cp.Status == StatusFailed && (r.cp.PauseReason == "confirmation_denied" || r.cp.PauseReason == "permission_denied")
	existingMsg := r.cp.Message
	r.mu.Unlock()
	if alreadyDenied {
		if existingMsg != "" {
			msg = existingMsg
		}
		_ = r.host.Notify(context.Background(), "macOS Auto-Install Stopped", msg)
		return
	}
	r.setState(context.Background(), "", StatusFailed, msg, reason)
	_ = r.host.Notify(context.Background(), "macOS Auto-Install Stopped", msg)
}
