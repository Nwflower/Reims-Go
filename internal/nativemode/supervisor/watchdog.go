package supervisor

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/internal/nativemode/prociso"
)

// WatchdogOps abstracts OS-level Agent/VMM handle termination and recovery
// actions so Watchdog's deadlock-free takeover sequence (native-mode-windows-v1.md §4.4)
// runs identically on real OS handles and deterministic fault-injection tests.
type WatchdogOps struct {
	// SendSoftExit attempts a bounded 1s soft-exit request and reports whether
	// the Agent exited cleanly (skipping forced termination when exited==true).
	SendSoftExit        func(ctx context.Context) (exited bool, err error)
	TerminateAgentWait  func(ctx context.Context, timeout time.Duration) error
	WaitVMMExit         func(ctx context.Context, pid uint32, createTime100ns int64, timeout time.Duration) error
	RestoreDesktopFirst func(shellWasExplorer bool) error
	RestoreHostWAL      func(ctx context.Context, store *journal.Store, j *journal.SessionJournal) error
	RelaunchWails       func(ctx context.Context) error
	Now100ns            func() int64
}

// Watchdog executes the deadlock-free fault takeover sequence specified in
// native-mode-windows-v1.md §4.4:
//  1. 1s soft-exit signal to hung Agent
//  2. If Agent did not exit cleanly, terminate hung Agent + wait for its OS
//     handle exit (destroying UI overlay and releasing session_lock & recovery_lock)
//  3. Acquire recovery_lock and session_lock
//  4. Verify user/session ownership & Agent exit; update recovery_owner while
//     preserving immutable recovery_started_at
//  5. Wait for recorded VMM (pid, create_time_100ns) exit
//  6. Restore desktop interactivity FIRST -> canonical WAL recovery -> Wails relaunch
type Watchdog struct {
	expectedAgent   journal.ProcessIdentity
	Store           *journal.Store
	SoftExitTimeout time.Duration
	KillWaitTimeout time.Duration
	VMMWaitTimeout  time.Duration
	Ops             WatchdogOps
}

func verifyWatchdogOwnerAndAgentDead(j *journal.SessionJournal) error {
	if err := j.VerifyOwner(); err != nil {
		return err
	}
	if j.Agent.PID > 0 {
		if j.Agent.CreateTime100ns <= 0 {
			return fmt.Errorf("%w: pid=%d lacks create_time_100ns", journal.ErrAgentStillAlive, j.Agent.PID)
		}
		alive, err := journal.ProcessAliveCheck(j.Agent.PID, j.Agent.CreateTime100ns)
		if err != nil || alive {
			return fmt.Errorf("%w: pid=%d (err=%v)", journal.ErrAgentStillAlive, j.Agent.PID, err)
		}
	}
	return nil
}

// TakeoverHungAgent runs the exact §4.4 deadlock-free recovery takeover.
func (w *Watchdog) TakeoverHungAgent(ctx context.Context) error {
	if w == nil || w.Store == nil {
		return errors.New("watchdog requires journal Store")
	}
	softTimeout := w.SoftExitTimeout
	if softTimeout <= 0 {
		softTimeout = time.Second
	}
	killTimeout := w.KillWaitTimeout
	if killTimeout <= 0 {
		killTimeout = 5 * time.Second
	}
	vmmTimeout := w.VMMWaitTimeout
	if vmmTimeout <= 0 {
		vmmTimeout = 10 * time.Second
	}
	nowFn := w.Ops.Now100ns
	if nowFn == nil {
		nowFn = journal.NowFileTime100ns
	}

	// A live peer refusing authority is not a hang. Never turn a rejected
	// handshake or soft-exit request into forced termination.
	agentExitedCleanly := false
	if w.Ops.SendSoftExit != nil {
		softCtx, cancel := context.WithTimeout(ctx, softTimeout)
		exited, err := w.Ops.SendSoftExit(softCtx)
		cancel()
		if errors.Is(err, prociso.ErrIPCUnauthorized) {
			return fmt.Errorf("watchdog takeover denied: %w", err)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil && exited {
			agentExitedCleanly = true
		}
	}

	// Step 2: If Agent did not exit cleanly, terminate hung Agent & wait for
	// original OS handle exit BEFORE acquiring recovery_lock (zero deadlock!).
	if !agentExitedCleanly {
		if w.Ops.TerminateAgentWait == nil {
			return errors.New("watchdog requires TerminateAgentWait when soft-exit did not confirm Agent exit")
		}
		if err := w.Ops.TerminateAgentWait(ctx, killTimeout); err != nil {
			return fmt.Errorf("watchdog terminate hung agent: %w", err)
		}
	}

	// Step 3: Acquire recovery_lock and session_lock after Agent is confirmed dead.
	// Allow a brief grace window for the OS kernel to finish closing file descriptors
	// of a multi-threaded process terminated by SIGKILL/TerminateProcess.
	recLock, err := acquireWatchdogLock(ctx, w.Store.TryAcquireRecoveryLock, journal.ErrRecoveryInProgress)
	if err != nil {
		return fmt.Errorf("watchdog acquire recovery_lock: %w", err)
	}
	defer recLock.Release()

	sessLock, err := acquireWatchdogLock(ctx, w.Store.TryAcquireSessionLock, journal.ErrSessionActive)
	if err != nil {
		return fmt.Errorf("watchdog acquire session_lock: %w", err)
	}
	defer sessLock.Release()

	// Step 4: Load journal, verify user/session ownership + Agent exit, and
	// persist watchdog ownership while preserving immutable recovery_started_at.
	j, exists, err := w.Store.Load()
	if err != nil {
		return fmt.Errorf("watchdog load journal: %w", err)
	}
	if !exists || !j.NeedsRecovery() {
		return nil
	}
	if w.expectedAgent.PID != 0 && j.Agent != w.expectedAgent {
		return errors.New("watchdog session changed during takeover")
	}
	if err := verifyWatchdogOwnerAndAgentDead(j); err != nil {
		return err
	}
	j.State = journal.StateFaultRecovery
	j.BeginRecovery("watchdog", nowFn())
	if err := w.Store.Save(j); err != nil {
		return fmt.Errorf("watchdog save fault_recovery journal: %w", err)
	}

	// Step 5: Wait for recorded VMM (terminated by RuntimeJob close) to fully exit.
	if j.VM.VMMPID > 0 {
		if w.Ops.WaitVMMExit == nil {
			return fmt.Errorf("%w: WatchdogOps.WaitVMMExit is nil for pid=%d", ErrVMMExitUnconfirmed, j.VM.VMMPID)
		}
		if err := w.Ops.WaitVMMExit(ctx, j.VM.VMMPID, j.VM.CreateTime100ns, vmmTimeout); err != nil {
			return fmt.Errorf("%w: watchdog wait VMM exit (pid=%d): %v", ErrVMMExitUnconfirmed, j.VM.VMMPID, err)
		}
	}

	// Step 6: Priority-ordered recovery: Desktop FIRST -> canonical WAL -> Wails.
	j.State = journal.StateRestoreHost
	if err := w.Store.Save(j); err != nil {
		return fmt.Errorf("watchdog save restore_host journal: %w", err)
	}
	var desktopErr error
	if w.Ops.RestoreDesktopFirst != nil {
		desktopErr = w.Ops.RestoreDesktopFirst(j.HostMutations.ShellWasExplorer)
	}
	var walErr error
	if w.Ops.RestoreHostWAL != nil {
		walErr = w.Ops.RestoreHostWAL(ctx, w.Store, j)
	}
	j.State = journal.StateRelaunchWails
	if err := w.Store.Save(j); err != nil {
		return errors.Join(desktopErr, walErr, fmt.Errorf("watchdog save relaunch_wails journal: %w", err))
	}
	var relaunchErr error
	if w.Ops.RelaunchWails != nil {
		if err := w.Ops.RelaunchWails(ctx); err != nil {
			relaunchErr = fmt.Errorf("desktop relaunch: %w", err)
		}
	}
	if desktopErr == nil && walErr == nil && !j.HasPendingItems() {
		j.State = journal.StateCompleted
		if err := w.Store.Save(j); err != nil {
			return errors.Join(relaunchErr, fmt.Errorf("watchdog persist completed journal: %w", err))
		}
		return relaunchErr
	}
	if desktopErr == nil && walErr == nil && j.HasPendingItems() {
		return errors.Join(ErrRecoveryIncomplete, relaunchErr)
	}
	return errors.Join(desktopErr, walErr, relaunchErr)
}

func acquireWatchdogLock[T any](ctx context.Context, try func() (T, error), retryErr error) (T, error) {
	const grace = 500 * time.Millisecond
	deadline := time.Now().Add(grace)
	for {
		lock, err := try()
		if err == nil || !errors.Is(err, retryErr) || time.Now().After(deadline) {
			return lock, err
		}
		timer := time.NewTimer(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			var zero T
			return zero, ctx.Err()
		case <-timer.C:
		}
	}
}
