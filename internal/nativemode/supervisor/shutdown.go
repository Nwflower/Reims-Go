package supervisor

import (
	"context"
	"fmt"

	"github.com/Nwflower/reims-go/internal/contracts/driver"
	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/internal/nativemode/overlay"
)

func (s *Supervisor) dispatchShutdownOrForce(ctx context.Context, ev PromptEvent, allowForce bool) (string, error) {
	switch ev.Action {
	case overlay.ActionShutdown:
		if !s.controlLost {
			return s.runShuttingDown(ctx)
		}
	case overlay.ActionForceStop:
		if allowForce && ev.SessionGen > 0 && ev.SessionGen == s.activeSessionGen {
			return s.runForceStopping(ctx, ev.SessionGen)
		}
	}
	return "", nil
}

func (s *Supervisor) runShuttingDown(ctx context.Context) (string, error) {
	if err := s.setState(journal.StateShuttingDown, true); err != nil {
		return "", err
	}
	if err := s.showOverlaySync(overlay.NewProgressCard("正在优雅关闭客体", "等待客体完成 ACPI 关机…", 50)); err != nil {
		return "", err
	}
	gen := s.activeSessionGen
	claimed := s.acpiClaimedGen == gen
	waitCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	type result struct {
		outcome GracefulOutcome
		code    int
		err     error
	}
	done := make(chan result, 1)
	go func() {
		if claimed {
			ev, err := s.cfg.Runtime.WaitGracefulExit(waitCtx, gen)
			done <- result{GracefulSentAck, ev.ExitCode, err}
			return
		}
		outcome, err := s.cfg.Runtime.RequestGracefulShutdown(waitCtx, gen)
		done <- result{outcome, 0, err}
	}()

	// An ACPI wait can outlive the control connection. Keep consuming
	// lifecycle events immediately. Only one non-destructive wait action
	// may carry over to the next card, never a pre-queued force confirmation.
	events := s.cfg.Events
	for {
		select {
		case r := <-done:
			if r.outcome != GracefulNotSent {
				s.acpiClaimedGen = gen
			}
			if r.err != nil || r.outcome == GracefulNotSent {
				return "", ctx.Err()
			}
			return s.finishWaitVMMExit(ctx, r.code)
		case <-ctx.Done():
			return "", ctx.Err()
		case ev, ok := <-events:
			if !ok {
				events = nil
				continue
			}
			if ev.Kind == "vmm_exited" && ev.SessionGen == gen {
				cancel()
			}
			if handled, res, err := s.handleSharedEvent(ctx, ev); handled {
				if err != nil || res != "" {
					return res, err
				}
				continue
			}
			if ev.Kind == "control_disconnected" {
				// Discard input from the old card. Only a fresh confirmation
				// on the redrawn menu may authorize a force stop.
				s.pendingAction = nil
				// Cancellation may race with delivery. Retain the single-shot
				// claim unless the runtime positively confirms not_sent.
				cancel()
				select {
				case r := <-done:
					if r.outcome != GracefulNotSent {
						s.acpiClaimedGen = gen
					}
				default:
					s.acpiClaimedGen = gen
				}
				return "", nil
			}
			if ev.Kind == "action" && ev.SessionGen == gen && gen != 0 && ev.Action == overlay.ActionContinueWait && s.pendingAction == nil {
				s.pendingAction = &ev
			}
		}
	}
}

func (s *Supervisor) runForceStopping(ctx context.Context, expectedSessionGen uint64) (string, error) {
	if expectedSessionGen == 0 || expectedSessionGen != s.activeSessionGen {
		return "", driver.ErrSessionGenerationMismatch
	}
	if err := s.setState(journal.StateForceStopping, true); err != nil {
		return "", err
	}
	if err := s.showOverlaySync(overlay.NewProgressCard("正在强制停止虚拟机", "校验会话代次并等待进程退出…", 70)); err != nil {
		return "", err
	}
	if err := s.cfg.Runtime.ForceStop(ctx, expectedSessionGen); err != nil {
		return "", err
	}
	return s.finishWaitVMMExit(ctx, 1)
}

func (s *Supervisor) finishWaitVMMExit(ctx context.Context, knownCode int) (string, error) {
	if err := s.setState(journal.StateWaitVMMExit, true); err != nil {
		return "", err
	}
	ev, err := s.cfg.Runtime.WaitExit(ctx, s.activeSessionGen)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrVMMExitUnconfirmed, err)
	}
	s.vmmConfirmedExited = true
	code := ev.ExitCode
	if code == 0 && knownCode != 0 {
		code = knownCode
	}
	if code == ExitCodeReboot {
		return "reboot", nil
	}
	return "done", nil
}
