package vm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/internal/nativemode/prociso"
)

// ErrAgentTerminationUnconfirmed keeps the desktop frozen until ownership can
// be re-established. A timed-out stop must never enable concurrent launches.
var ErrAgentTerminationUnconfirmed = errors.New("native agent exit unconfirmed; VM operations remain frozen")

type agentProcess interface {
	Wait(time.Duration) (bool, error)
	TerminateAndWait(time.Duration) error
}

func abortNativeAgent(ctx context.Context, root string, proc agentProcess, id journal.ProcessIdentity) error {
	store := journal.NewStore(root)
	exited, waitErr := requestAgentExit(ctx, store, proc, id)
	if !exited {
		if err := proc.TerminateAndWait(3 * time.Second); err != nil {
			return errors.Join(ErrAgentTerminationUnconfirmed, waitErr, err)
		}
	}
	return recoverAbortedHandoff(store, id)
}

// The Agent may still be publishing its ticket when the handoff is canceled.
func requestAgentExit(ctx context.Context, store *journal.Store, proc agentProcess, id journal.ProcessIdentity) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	sent := false
	for {
		if exited, err := proc.Wait(20 * time.Millisecond); err != nil || exited {
			return exited, err
		}
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if sent {
			continue
		}
		var rec struct {
			PID      uint32 `json:"agent_pid"`
			Created  int64  `json:"agent_create_time_100ns"`
			Endpoint string `json:"endpoint"`
			Ticket   string `json:"ticket"`
		}
		raw, err := os.ReadFile(filepath.Join(store.Dir(), "agent-ipc.json"))
		if err != nil || json.Unmarshal(raw, &rec) != nil || id.CreateTime100ns <= 0 || rec.PID != id.PID || rec.Created != id.CreateTime100ns || rec.Ticket == "" || rec.Endpoint == "" {
			continue
		}
		client, err := prociso.DialLocalIPCContext(ctx, rec.Endpoint, rec.Ticket)
		if err != nil {
			continue
		}
		sent = true
		// Cancellation can close the pipe before the reply. Only process exit counts.
		_ = client.CallContext(ctx, "soft_exit", nil, nil)
		_ = client.Close()
	}
}

// Before Wails exits the Agent cannot have begun reclaim. Close only that
// specific abandoned session, leaving any actual host mutations for recovery.
func recoverAbortedHandoff(store *journal.Store, id journal.ProcessIdentity) error {
	recovery, err := store.TryAcquireRecoveryLock()
	if err != nil {
		return err
	}
	defer recovery.Release()
	session, err := store.TryAcquireSessionLock()
	if err != nil {
		return err
	}
	defer session.Release()
	j, exists, err := store.Load()
	if err != nil || !exists || !j.NeedsRecovery() {
		return err
	}
	if id.PID == 0 || id.CreateTime100ns <= 0 || j.Agent != id || j.HasPendingItems() || j.VM.VMMPID != 0 {
		return fmt.Errorf("%w: cannot close session %s automatically", journal.ErrIncompleteJournal, j.SessionID)
	}
	switch j.State {
	case journal.StateJournalLocked, journal.StateOverlayUp, journal.StateWailsDetached,
		journal.StateRestoreHost, journal.StateRelaunchWails:
	default:
		return fmt.Errorf("%w: unexpected handoff state %s", journal.ErrIncompleteJournal, j.State)
	}
	if err := j.VerifyRecoveryPreconditions(); err != nil {
		return err
	}
	j.BeginRecovery("wails", journal.NowFileTime100ns())
	j.State = journal.StateFailed
	return store.Save(j)
}
