package supervisor

import (
	"context"
	"fmt"
	"time"

	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/internal/nativemode/overlay"
)

func (s *Supervisor) runningGuest() bool {
	return s.vmmLaunched && !s.vmmConfirmedExited && !s.vmmParked
}

// Once startup has published the child identity, a failed checkpoint must
// never unwind the kill-on-close job. Keep retrying subsequent checkpoints,
// retaining the first diagnostic even if every later write fails too.
func (s *Supervisor) saveJournal(reason string) error {
	err := s.cfg.Store.Save(&s.journal)
	if err != nil && s.runningGuest() {
		if s.saveErr == nil {
			s.saveErr = fmt.Errorf("persist %s: %w", reason, err)
		}
		return nil
	}
	return err
}

// superviseWithoutOverlay keeps the lock and job alive until the running
// generation has exited. Neither a lost event source nor a failed ACPI call
// proves process exit. Poll as a fallback for lost notifications and transient
// OS identity query failures.
func (s *Supervisor) superviseWithoutOverlay(parent context.Context) {
	ctx, cancel := context.WithCancel(context.WithoutCancel(parent))
	defer cancel()
	gen := s.activeSessionGen
	events, stop := s.cfg.Events, parent.Done()
	poll := time.NewTicker(250 * time.Millisecond)
	defer poll.Stop()

	var acpiDone <-chan GracefulOutcome
	shutdown := func() {
		if gen == 0 || s.acpiClaimedGen == gen {
			return
		}
		s.acpiClaimedGen = gen
		done := make(chan GracefulOutcome, 1)
		acpiDone = done
		go func() {
			outcome, _ := s.cfg.Runtime.RequestGracefulShutdown(ctx, gen)
			done <- outcome
		}()
	}
	// The progress card may have failed after the user chose shutdown,
	// before runShuttingDown had a chance to submit the request.
	if s.State() == journal.StateShuttingDown {
		shutdown()
	}
	for {
		select {
		case <-stop:
			stop = nil
			shutdown()
		case outcome := <-acpiDone:
			acpiDone = nil
			// A timeout or lost reply can still mean ACPI was delivered.
			if outcome == GracefulNotSent {
				s.acpiClaimedGen = 0
			}
		case <-poll.C:
			if stopped, err := s.cfg.Runtime.VerifyStopped(ctx, gen); err == nil && stopped {
				s.vmmConfirmedExited = true
				return
			}
		case ev, ok := <-events:
			if !ok {
				events = nil
				continue
			}
			if ev.Kind == "broker_lost" || ev.Kind == "control_disconnected" {
				// A failed broker WAL write must not relinquish the job.
				_, _, _ = s.handleSharedEvent(ctx, ev)
				continue
			}
			if ev.SessionGen != gen || gen == 0 {
				continue
			}
			switch ev.Kind {
			case "vmm_exited":
				if _, err := s.cfg.Runtime.WaitExit(ctx, gen); err == nil {
					s.vmmConfirmedExited = true
					return
				}
			case "hotkey":
				if s.hotkeyDedup.Accept(gen, ev.SessionGen, ev.Hotkey, ev.Channel) {
					shutdown()
				}
			case "action":
				// Without a visible confirmation card, no action can authorize
				// a force stop, even after a disconnect or shutdown timeout.
				if ev.Action == overlay.ActionShutdown {
					shutdown()
				}
			}
		}
	}
}
