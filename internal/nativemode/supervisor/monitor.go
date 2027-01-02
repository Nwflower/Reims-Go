package supervisor

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/internal/nativemode/prociso"
)

// Heartbeat is sampled independently of the runtime event queue. Generation
// distinguishes repeated visits to the same phase between two samples.
type Heartbeat struct {
	BindingSession    string
	Phase             journal.SessionState
	Generation        int
	OverlayResponsive bool
}

func (s *Supervisor) Heartbeat() Heartbeat {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := Heartbeat{Phase: s.state, Generation: len(s.history)}
	if s.state == journal.StateWailsDetached {
		// Published only after the atomic WAL replacement has finished.
		h.BindingSession = s.bindingSession
	}
	return h
}

type Monitor struct {
	Ready                 func() error
	Bound                 func(context.Context, *journal.SessionJournal) error
	AdmissionTimeout      time.Duration
	Agent                 journal.ProcessIdentity
	Interval, HangTimeout time.Duration
	Ping                  func(context.Context) (Heartbeat, error)
	StageTimeout          func(journal.SessionState) time.Duration
}

// Never time out a guest, a user decision or a graceful shutdown wait.
func stageLimit(state journal.SessionState) time.Duration {
	switch state {
	case journal.StateBrokerArmed, journal.StateJournalLocked, journal.StateOverlayUp, journal.StateWailsDetached, journal.StateRelaunchWails:
		return 30 * time.Second
	case journal.StateReclaimHost, journal.StateLaunchRuntime, journal.StateRestoreHost, journal.StateWaitVMMExit, journal.StateForceStopping:
		return 2 * time.Minute
	case journal.StateSuspending:
		return 10 * time.Minute
	}
	return 0
}

// Run monitors until the original OS process exits or a hang is confirmed.
// The process waiter always wins independently of blocked IPC or UI probes.
func (w *Watchdog) Run(ctx context.Context, m Monitor) error {
	if w == nil || w.Store == nil || m.Agent.PID == 0 || m.Agent.CreateTime100ns <= 0 || m.Ping == nil {
		return errors.New("missing watchdog store, identity or ping")
	}
	if m.Interval <= 0 {
		m.Interval = 2 * time.Second
	}
	if m.HangTimeout <= 0 {
		m.HangTimeout = 5 * time.Second
	}
	if m.Interval >= m.HangTimeout {
		return errors.New("heartbeat interval must be shorter than hang timeout")
	}
	if m.StageTimeout == nil {
		m.StageTimeout = stageLimit
	}
	monitor, cancel := context.WithCancel(ctx)
	defer cancel()
	exited := make(chan error, 1)
	armed := make(chan struct{})
	go func() {
		exited <- prociso.WaitProcessExitArmed(monitor, m.Agent.PID, uint64(m.Agent.CreateTime100ns), armed)
	}()
	if m.AdmissionTimeout <= 0 {
		m.AdmissionTimeout = 15 * time.Second
	}
	admission := time.NewTimer(m.AdmissionTimeout)
	defer admission.Stop()
	if m.Ready != nil {
		select {
		case <-armed:
		case err := <-exited:
			return fmt.Errorf("supervisor died before watchdog binding: %v", err)
		case <-ctx.Done():
			return ctx.Err()
		case <-admission.C:
			return errors.New("watchdog binding timeout")
		}
		if err := m.firstHeartbeat(monitor, exited, admission.C); err != nil {
			return err
		}
		if err := m.Ready(); err != nil {
			return err
		}
	}
	samples := make(chan Heartbeat)
	ticker := time.NewTicker(min(m.Interval, 50*time.Millisecond))
	defer ticker.Stop()
	go m.sample(monitor, ticker.C, samples)
	silence := time.NewTimer(m.HangTimeout)
	defer silence.Stop()
	var session string
	currentWAL := func() *journal.SessionJournal {
		j, ok, err := w.Store.Load()
		if err != nil || !ok || j.Agent != m.Agent || j.SessionID == "" || j.VerifyOwner() != nil {
			return nil
		}
		return j
	}
	// The supervisor pauses writes while waiting for our binding receipt.
	// Once bound, no admission timer or further WAL read can revoke it.
	bind := func(hb Heartbeat) error {
		if session != "" || (m.Bound != nil && hb.BindingSession == "") {
			return nil
		}
		j := currentWAL()
		if j == nil {
			return nil
		}
		if m.Bound != nil {
			if j.SessionID != hb.BindingSession || j.State != journal.StateWailsDetached {
				return nil
			}
			bindCtx, stop := context.WithTimeout(monitor, m.HangTimeout)
			defer stop()
			if err := m.Bound(bindCtx, j); err != nil {
				return err
			}
		}
		session = j.SessionID
		admission.Stop()
		ticker.Reset(m.Interval)
		return nil
	}
	var stage *time.Timer
	var deadline <-chan time.Time
	var last Heartbeat
	defer func() {
		if stage != nil {
			stage.Stop()
		}
	}()
	dead := false
supervising:
	for {
		select {
		case <-admission.C:
			if session == "" {
				return errors.New("supervisor WAL admission timeout")
			}
		case <-ctx.Done():
			return ctx.Err()
		case err := <-exited:
			if err != nil {
				return fmt.Errorf("monitor supervisor: %w", err)
			}
			dead = true
			break supervising
		case hb := <-samples:
			if err := bind(hb); err != nil {
				return fmt.Errorf("watchdog session binding: %w", err)
			}
			silence.Reset(m.HangTimeout)
			if hb != last {
				last = hb
				if stage != nil {
					stage.Stop()
				}
				deadline = nil
				if d := m.StageTimeout(hb.Phase); d > 0 {
					stage = time.NewTimer(d)
					deadline = stage.C
				}
			}
		case <-silence.C:
			// A pre-handoff hang may prevent the binding ping itself. A
			// matching WAL still authorizes recovery, never a handoff ACK.
			if session == "" && currentWAL() == nil {
				silence.Reset(m.HangTimeout)
				continue
			}
			break supervising
		case <-deadline:
			if session == "" && currentWAL() == nil {
				stage.Reset(m.StageTimeout(last.Phase))
				continue
			}
			break supervising
		}
	}
	cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	// No authority to touch another session, even if it won the lock between
	// the kernel notification and this read. Pre-admission exits have no WAL.
	j, exists, err := w.Store.Load()
	if err != nil {
		return err
	}
	if !exists || j.Agent != m.Agent || (session != "" && session != j.SessionID) {
		return errors.New("supervisor exited without matching session WAL")
	}
	if err := j.VerifyOwner(); err != nil {
		return err
	}
	if !j.NeedsRecovery() {
		return nil
	}
	takeover := *w
	takeover.expectedAgent = m.Agent
	if dead {
		takeover.Ops.SendSoftExit = func(context.Context) (bool, error) { return true, nil }
	}
	return takeover.TakeoverHungAgent(ctx)
}

func (m Monitor) firstHeartbeat(ctx context.Context, exited <-chan error, admission <-chan time.Time) error {
	probe, cancel := context.WithTimeout(ctx, m.HangTimeout)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		hb, err := m.Ping(probe)
		if err == nil && !hb.OverlayResponsive {
			err = errors.New("overlay unresponsive")
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			return fmt.Errorf("initial watchdog heartbeat: %w", err)
		}
		return probe.Err()
	case err := <-exited:
		return fmt.Errorf("supervisor exited during initial heartbeat: %v", err)
	case <-admission:
		return errors.New("watchdog admission timeout during initial heartbeat")
	case <-probe.Done():
		return probe.Err()
	}
}

func (m Monitor) sample(ctx context.Context, ticks <-chan time.Time, samples chan<- Heartbeat) {
	for {
		hb, err := m.Ping(ctx)
		if err == nil && hb.OverlayResponsive {
			select {
			case samples <- hb:
			case <-ctx.Done():
				return
			}
		}
		select {
		case <-ticks:
		case <-ctx.Done():
			return
		}
	}
}
