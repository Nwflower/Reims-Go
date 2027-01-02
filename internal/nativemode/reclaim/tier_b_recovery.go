package reclaim

import (
	"errors"
	"fmt"
	"time"

	"github.com/Nwflower/reims-go/internal/nativemode/journal"
)

// RecoverApps idempotently restores every Tier B app entry from any crash
// point in the 5-state WAL lifecycle. Every transition and Save is checked;
// launch never runs until WALRestorePending is persisted, deduplication scan
// errors fail closed, and only images verified in AuthorizedImages are launched.
func (e *TierBExecutor) RecoverApps(
	store *journal.Store,
	j *journal.SessionJournal,
	owner string,
) error {
	if j == nil {
		return errors.New("session journal is nil")
	}
	if len(j.Reclaim.Apps) == 0 {
		return nil
	}
	ops, cache := e.ops(len(j.Reclaim.Apps) == 1)
	defer cache.Close()
	// Preserve Store.Save's legacy zero-schema initialization even on I/O failure.
	if store != nil && ops.save == nil && j.Schema == 0 {
		j.Schema = journal.SchemaVersion
	}
	j, save := ops.stage(store, j)
	j.BeginRecovery(owner, ops.Now100ns())
	var pending []int
	var paths []string
	wanted := make(map[string]bool)
	ts := j.TSSessionID
	if j.CrossedBoot() {
		ts = journal.CurrentTSSessionID()
	}
	claimed := make(map[uint32]bool)
	for _, app := range j.Reclaim.Apps {
		if app.Phase == journal.WALRestored && app.RestoredPID != 0 {
			claimed[app.RestoredPID] = true
		}
	}
	var firstErr error
	recordErr := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}

	for i := range j.Reclaim.Apps {
		app := &j.Reclaim.Apps[i]
		if j.Reclaim.Tier == TierARM && (app.Phase == journal.WALCommitted || app.Phase == journal.WALRestorePending) {
			alive, err := ops.IsAlive(app.PID, app.CreateTime100ns)
			if err != nil {
				recordErr(err)
				continue
			}
			if alive {
				if j.BrokerLost && closePending(app, e.grace()) {
					recordErr(fmt.Errorf("%w: pid %d", ErrClosePending, app.PID))
					continue
				}
				app.RestoredPID = app.PID
				claimed[app.PID] = true
				recordErr(j.TransitionAppPhase(i, journal.WALRestored))
				continue
			}
		}
		switch app.Phase {
		case journal.WALRestored, journal.WALSkippedUnsaved, journal.WALFailed:
			continue
		case journal.WALIntentPending:
			if err := j.TransitionAppPhase(i, journal.WALRestored); err != nil {
				recordErr(err)
				continue
			}
			continue
		case journal.WALMutating:
			alive, err := ops.IsAlive(app.PID, app.CreateTime100ns)
			if err != nil {
				recordErr(fmt.Errorf("verify pid %d: %w", app.PID, err))
				continue
			}
			if alive {
				// A crash between posting WM_CLOSE and saving the timestamp
				// leaves delivery unknown. Grant one full grace period on retry.
				if closePending(app, e.grace()) {
					recordErr(fmt.Errorf("%w: pid %d", ErrClosePending, app.PID))
					continue
				}
				if err := j.TransitionAppPhase(i, journal.WALRestored); err != nil {
					recordErr(err)
					continue
				}
				continue
			}
			if err := j.TransitionAppPhase(i, journal.WALCommitted); err != nil {
				recordErr(err)
				continue
			}
			fallthrough
		case journal.WALCommitted:
			if err := j.TransitionAppPhase(i, journal.WALRestorePending); err != nil {
				recordErr(err)
				continue
			}
		case journal.WALRestorePending:
			// Already persisted as restore_pending.
		default:
			recordErr(fmt.Errorf("%w: unknown app WAL phase %q for %s", journal.ErrInvalidWALTransition, app.Phase, app.ImagePath))
			continue
		}

		pending = append(pending, i)
		path := journal.NormalizePath(app.ImagePath)
		if !wanted[path] {
			paths = append(paths, path)
			wanted[path] = true
		}
	}
	if err := save(); err != nil {

		return fmt.Errorf("persist recovery header and app phases: %w", err)
	}

	if len(pending) == 0 {
		return firstErr
	}

	var matches map[string][]journal.ProcessIdentity
	var scanErr error
	faults := make(map[string]error)
	if ops.FindBatch != nil {
		matches, faults, scanErr = ops.FindBatch(paths, j.RecoveryStartedAt, ts, j.UserSID)
	} else {
		matches = make(map[string][]journal.ProcessIdentity)
		for _, path := range paths {
			matches[path], faults[path] = ops.FindSince(path, j.RecoveryStartedAt, ts, j.UserSID)
		}
	}
	for _, i := range pending {
		app := &j.Reclaim.Apps[i]
		path := journal.NormalizePath(app.ImagePath)
		err := scanErr
		if err == nil {
			err = faults[path]
		}
		if err != nil {
			app.Error = fmt.Sprintf("dedup scan failed: %v", err)
			recordErr(fmt.Errorf("dedup scan for %s: %w", app.ImagePath, err))
			continue
		}
		app.RestoredPID = 0
		for len(matches[path]) > 0 {
			match := matches[path][0]
			matches[path] = matches[path][1:]
			if match.PID != 0 && !claimed[match.PID] {
				app.RestoredPID = match.PID
				break
			}
		}
		if app.RestoredPID != 0 {
			claimed[app.RestoredPID] = true
			app.Error = ""
			if err := j.TransitionAppPhase(i, journal.WALRestored); err != nil {
				recordErr(err)
				continue
			}
			continue
		}

		if IsDenylistedImage(app.ImagePath) {
			app.Error = "refused to relaunch denylisted image"
			if err := j.TransitionAppPhase(i, journal.WALFailed); err != nil {
				recordErr(err)
			}
			recordErr(fmt.Errorf("refused to relaunch denylisted image %s", app.ImagePath))
			continue
		}

		expectedDigest, authorized := e.lookupAuthorizedDigest(app.ImagePath)
		if !authorized {
			app.Error = ErrUnauthorizedRelaunch.Error()
			recordErr(fmt.Errorf("%w: %s", ErrUnauthorizedRelaunch, app.ImagePath))
			// Leave in WALRestorePending so recovery stays incomplete until
			// the trusted manifest is supplied (or user explicitly resolves).
			continue
		}

		pid, err := ops.LaunchImage(app.ImagePath, expectedDigest)
		if err != nil {
			app.Error = err.Error()
			if tErr := j.TransitionAppPhase(i, journal.WALFailed); tErr != nil {
				recordErr(tErr)
			}
			recordErr(err)
		} else if pid == 0 || claimed[pid] {
			recordErr(fmt.Errorf("unverified or already restored pid %d for %s", pid, app.ImagePath))
		} else {
			claimed[pid] = true
			app.Error = ""
			app.RestoredPID = pid
			if tErr := j.TransitionAppPhase(i, journal.WALRestored); tErr != nil {
				recordErr(tErr)
			}
		}
	}
	if err := save(); err != nil {
		return fmt.Errorf("persist recovery outcomes: %w", err)
	}
	return firstErr
}

func closePending(app *journal.AppReclaimEntry, grace time.Duration) bool {
	if app.CloseRequestedAtUnixNano == 0 {
		app.CloseRequestedAtUnixNano = time.Now().UnixNano()
	}
	return time.Since(time.Unix(0, app.CloseRequestedAtUnixNano)) < grace
}
