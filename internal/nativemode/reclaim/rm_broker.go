package reclaim

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/internal/nativemode/prociso"
)

const TierARM = "tier_a_rm"

// BrokerAccess is sent only through the authenticated bootstrap connection.
// Both participants open their own persistent channel before desktop detach.
type BrokerAccess struct {
	Endpoint       string
	AgentTicket    string
	WatchdogTicket string
	Identity       journal.ProcessIdentity
}

type restartSession interface {
	ShutdownRegistered() error
	RestoreAndEnd() error
	EndSessionOnly() error
}

type brokerService struct {
	agent    journal.ProcessIdentity
	mu       sync.Mutex
	watchdog atomic.Pointer[journal.ProcessIdentity]
	session  restartSession
	prepare  func([]TargetApp, map[uint32]bool) (restartSession, error)
	done     chan struct{}
	stop     sync.Once
	finished bool
}

func prepareSession(targets []TargetApp, protected map[uint32]bool) (restartSession, error) {
	ts := journal.CurrentTSSessionID()
	expected := make([]RMCandidateInfo, 0, len(targets))
	for _, target := range targets {
		live, err := InspectLiveProcess(target.PID)
		if err != nil || live.CreateTime100ns != target.CreateTime100ns || live.UserSID == "" || live.UserSID != journal.CurrentUserSID() ||
			live.Elevated || IsDenylistedImage(live.ImagePath) || protected[target.PID] || live.TSSessionID != ts {
			return nil, ErrRMUnverified
		}
		expected = append(expected, RMCandidateInfo{PID: live.PID, CreateTime100ns: live.CreateTime100ns})
	}
	eligible, skipped, err := ProbeRMEligible(targets, ts, protected)
	if err != nil {
		return nil, err
	}
	if len(skipped) > 0 {
		return nil, ErrRMUnverified
	}
	if err := VerifyRMExactBatch(expected, eligible, ts, protected); err != nil {
		return nil, err
	}
	return PrepareShutdownSession(eligible, ts, protected)
}

func (b *brokerService) handle(peer prociso.PeerIdentity, req prociso.IPCRequest) prociso.IPCResponse {
	b.mu.Lock()
	defer b.mu.Unlock()
	agent := peer.PID == b.agent.PID
	wd := b.watchdog.Load()
	var owner journal.ProcessIdentity
	if wd != nil {
		owner = *wd
	}
	if agent {
		owner = b.agent
	}
	if owner.PID != peer.PID || owner.PID == 0 {
		return prociso.IPCResponse{Error: "unknown broker peer"}
	}
	if !prociso.MatchesProcess(peer.PID, owner) {
		return prociso.IPCResponse{Error: "stale broker peer"}
	}
	ok := prociso.IPCResponse{OK: true}
	switch req.Method {
	case "ping":
		return ok
	case "bind_watchdog":
		var id journal.ProcessIdentity
		if !agent || wd != nil || json.Unmarshal(req.Params, &id) != nil || !prociso.MatchesProcess(id.PID, id) {
			return prociso.IPCResponse{Error: "invalid watchdog identity"}
		}
		b.watchdog.Store(&id)
		return ok
	case "register_and_shutdown":
		var targets []TargetApp
		if !agent || b.finished || b.session != nil || wd == nil || json.Unmarshal(req.Params, &targets) != nil || len(targets) == 0 {
			return prociso.IPCResponse{Error: "invalid shutdown request"}
		}
		protected := map[uint32]bool{b.agent.PID: true, wd.PID: true, uint32(os.Getpid()): true}
		sess, err := b.prepare(targets, protected)
		if errors.Is(err, ErrRMBlocked) || errors.Is(err, ErrRMUnverified) {
			// This explicit pre-mutation rejection alone permits auto to try WM_CLOSE.
			ok.Result = json.RawMessage(`{"unavailable":true}`)
			return ok
		}
		if err != nil {
			return prociso.IPCResponse{Error: err.Error()}
		}
		b.session = sess
		if err := sess.ShutdownRegistered(); err != nil {
			return prociso.IPCResponse{Error: err.Error()}
		}
		return ok
	case "restart", "close_session":
		b.finished = true
		var err error
		if b.session != nil {
			if req.Method == "restart" {
				err = b.session.RestoreAndEnd()
			} else {
				err = b.session.EndSessionOnly()
			}
			b.session = nil
		}
		if req.Method == "close_session" {
			ok.OnDelivery = func(error) { b.stop.Do(func() { close(b.done) }) }
		}
		if err != nil {
			ok.OK = false
			ok.Error = err.Error()
		}
		return ok
	}
	return prociso.IPCResponse{Error: "unsupported broker method"}
}

// ServeRMBroker owns the primary RM handle independently of the supervisor.
// An orphan exits only after both authenticated owners have disappeared.
func ServeRMBroker(ctx context.Context, agent journal.ProcessIdentity, ready func(BrokerAccess) error) error {
	b := &brokerService{agent: agent, prepare: prepareSession, done: make(chan struct{})}
	return b.serve(ctx, ready)
}

func (b *brokerService) serve(ctx context.Context, ready func(BrokerAccess) error) error {
	tickets := journal.NewTicketStore(30 * time.Second)
	a, err := tickets.Issue()
	if err != nil {
		return err
	}
	w, err := tickets.Issue()
	if err != nil {
		return err
	}
	srv, err := prociso.NewLocalIPCServer("rm-"+journal.GenerateSessionID(), tickets, b.handle)
	if err != nil {
		return err
	}
	// Never synchronously join a handler that may be stuck in an RM syscall.
	// The dedicated broker process exits after this bounded cleanup.
	defer func() {
		done := make(chan struct{})
		go func() {
			defer close(done)
			srv.Close()
			b.mu.Lock()
			defer b.mu.Unlock()
			if b.session != nil {
				_ = b.session.EndSessionOnly()
				b.session = nil
			}
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	}()
	id := journal.ProcessIdentity{PID: uint32(os.Getpid())}
	id.CreateTime100ns, _ = journal.ProcessCreateTime100ns(id.PID)
	if err := ready(BrokerAccess{srv.Endpoint(), a, w, id}); err != nil {
		return err
	}
	watch, cancel := context.WithCancel(ctx)
	defer cancel()
	orphan := make(chan error, 1)
	go func() {
		wait := func(id journal.ProcessIdentity) error {
			return prociso.WaitProcessExit(watch, id.PID, uint64(id.CreateTime100ns))
		}
		err := wait(b.agent)
		if wd := b.watchdog.Load(); err == nil && wd != nil {
			err = wait(*wd)
		}
		orphan <- err
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-b.done:
		return nil
	case err := <-orphan:
		return err
	}
}

// BrokerClient serializes calls on a pre-authenticated connection. No ticket
// is written to the journal or needed again during a long guest session.
type BrokerClient struct {
	conn *prociso.LocalIPCClient
}

func DialBroker(ctx context.Context, access BrokerAccess, watchdog bool) (*BrokerClient, error) {
	ticket := access.AgentTicket
	if watchdog {
		ticket = access.WatchdogTicket
	}
	c, err := prociso.DialProcessIPC(ctx, access.Endpoint, ticket, access.Identity)
	if err != nil {
		return nil, err
	}
	client := &BrokerClient{conn: c}
	if err := client.Ping(ctx); err != nil {
		client.Close()
		return nil, err
	}
	return client, nil
}
func (c *BrokerClient) Close() { _ = c.conn.Close() }
func (c *BrokerClient) Ping(ctx context.Context) error {
	return c.conn.CallContext(ctx, "ping", nil, nil)
}
func (c *BrokerClient) BindWatchdog(ctx context.Context, id journal.ProcessIdentity) error {
	return c.conn.CallContext(ctx, "bind_watchdog", id, nil)
}
func (c *BrokerClient) Restart(ctx context.Context) error {
	return c.conn.CallContext(ctx, "restart", nil, nil)
}
func (c *BrokerClient) CloseSession(ctx context.Context) error {
	return c.conn.CallContext(ctx, "close_session", nil, nil)
}

// RestartWithBroker persists restore_pending before RM can create any process.
// Always follow this with RecoverApps: even successful RM calls can restart
// only a subset. The normal dedup scan claims any PIDs RM already created.
func RestartWithBroker(ctx context.Context, store *journal.Store, j *journal.SessionJournal, c *BrokerClient) error {
	if j.Reclaim.Tier != TierARM {
		return nil
	}
	for i, app := range j.Reclaim.Apps {
		if app.Phase == journal.WALCommitted {
			if err := j.TransitionAppPhase(i, journal.WALRestorePending); err != nil {
				return err
			}
		}
	}
	if err := store.Save(j); err != nil {
		return err
	}
	if !j.BrokerLost && c != nil && c.Restart(ctx) == nil {
		return nil
	}
	j.BrokerLost = true
	return store.Save(j)
}

// CloseWithBroker commits the complete fallback manifest before dispatch.
// Lost replies never cause another shutdown. Recovery checks original PIDs
// even for committed entries because the RPC may not have arrived at all.
func (e *TierBExecutor) CloseWithBroker(ctx context.Context, store *journal.Store, dst *journal.SessionJournal, targets []TargetApp, protected map[uint32]bool, c *BrokerClient, auto bool) ([]SkippedTarget, error) {
	ops, cache := e.ops(len(targets) == 1)
	defer cache.Close()
	entries, skipped := e.authorizedApps(ops, dst, targets, protected)
	if len(entries) == 0 {
		return skipped, nil
	}
	j, save := ops.stage(store, dst)
	j.Reclaim = journal.ReclaimSection{Tier: TierARM, Apps: entries}
	verified := make([]TargetApp, len(entries))
	for i, app := range entries {
		verified[i] = TargetApp{PID: app.PID, CreateTime100ns: app.CreateTime100ns}
	}
	for _, phase := range []journal.WALPhase{journal.WALIntentPending, journal.WALMutating, journal.WALCommitted} {
		for i := range entries {
			if err := j.TransitionAppPhase(i, phase); err != nil {
				return skipped, err
			}
		}
		if err := save(); err != nil {
			return skipped, fmt.Errorf("save Tier A %s: %w", phase, err)
		}
	}
	var reply struct{ Unavailable bool }
	if err := c.conn.CallContext(ctx, "register_and_shutdown", verified, &reply); err != nil {
		return skipped, fmt.Errorf("RM Broker shutdown: %w", err)
	}
	if !reply.Unavailable {
		return skipped, nil
	}
	if !auto {
		return skipped, ErrRMBlocked
	}
	// The broker positively confirmed no mutation. Revalidate the same PIDs
	// (including creation time) before starting the Tier B transaction.
	more, err := e.CloseApps(ctx, store, dst, verified, protected)
	return append(skipped, more...), err
}
