package hostcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/internal/nativemode/prociso"
	"github.com/Nwflower/reims-go/internal/nativemode/reclaim"
	"github.com/Nwflower/reims-go/internal/nativemode/supervisor"
)

func (h *cliHostOps) HelperIdentities() (journal.ProcessIdentity, journal.ProcessIdentity) {
	return h.watchdog, h.brokerID
}

func (h *cliHostOps) BrokerEndpoint() string { return h.brokerEndpoint }

type watchdogBootstrap struct {
	Broker  reclaim.BrokerAccess
	Desktop journal.ProcessIdentity
}

// Each helper gets its own single-use bootstrap channel. Only the actual
// spawned PID can confirm readiness, after checking job independence itself.
func (h *cliHostOps) startHelper(ctx context.Context, role reclaim.TrustedLaunchRole, access *reclaim.BrokerAccess) (err error) {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	pid := uint32(os.Getpid())
	ct, ok := journal.ProcessCreateTime100ns(pid)
	if !ok || ct <= 0 {
		return errors.New("invalid supervisor identity")
	}
	args, err := role.Arguments()
	if err != nil {
		return err
	}
	tickets := journal.NewTicketStore(30 * time.Second)
	token, err := tickets.Issue()
	if err != nil {
		return err
	}
	var child journal.ProcessIdentity
	bound := make(chan error, 1)
	spawned := make(chan struct{})
	ready := make(chan error, 1)
	notify := func(err error) {
		select {
		case ready <- err:
		default:
		}
	}
	srv, err := prociso.NewLocalIPCServer("helper-"+journal.GenerateSessionID(), tickets, func(peer prociso.PeerIdentity, req prociso.IPCRequest) prociso.IPCResponse {
		<-spawned
		if !prociso.MatchesProcess(peer.PID, child) {
			return prociso.IPCResponse{Error: "unexpected helper PID"}
		}
		if role == reclaim.RoleRMBroker && req.Method == "broker_ready" {
			var a reclaim.BrokerAccess
			if json.Unmarshal(req.Params, &a) != nil || a.Identity != child {
				return prociso.IPCResponse{Error: "invalid broker identity"}
			}
			*access = a
			return prociso.IPCResponse{OK: true, OnDelivery: notify}
		}
		if role == reclaim.RoleWatchdog {
			switch req.Method {
			case "bootstrap":
				data, _ := json.Marshal(watchdogBootstrap{Broker: *access, Desktop: journal.ProcessIdentity{
					PID: h.proof.WailsPID, CreateTime100ns: h.proof.WailsCreateTime100ns,
				}})
				return prociso.IPCResponse{OK: true, Result: data}
			case "watchdog_ready":
				return prociso.IPCResponse{OK: true, OnDelivery: notify}
			case "watchdog_bound":
				var session string
				if json.Unmarshal(req.Params, &session) != nil || session == "" || session != h.heartbeat().BindingSession {
					return prociso.IPCResponse{Error: "watchdog WAL session mismatch"}
				}
				return prociso.IPCResponse{OK: true, OnDelivery: func(err error) {
					select {
					case bound <- err:
					default:
					}
				}}
			case "ping":
				hb := h.heartbeat()
				hb.OverlayResponsive = h.probeOverlay()
				data, _ := json.Marshal(hb)
				return prociso.IPCResponse{OK: true, Result: data}
			}
		}
		return prociso.IPCResponse{Error: "invalid helper request"}
	})
	if err != nil {
		return err
	}
	defer func() {
		if err != nil || role == reclaim.RoleRMBroker {
			srv.Close()
		}
	}()
	args = append(args, "--agent-pid", strconv.Itoa(os.Getpid()), "--agent-create-time", strconv.FormatInt(ct, 10), "--agent-pipe", srv.Endpoint(), "--agent-ticket", token)
	if role == reclaim.RoleWatchdog {
		args = append(args, "--data-root", h.dataRoot, "--authorized-manifest", h.manifestPath, "--wails-exe", h.wailsExe, "--wails-sha256", h.wailsSHA256, "--recovery-mode", "auto")
	}
	spawn := h.spawn
	if spawn == nil {
		spawn = prociso.SpawnDetachedIndependent
	}
	proc, err := spawn(exe, args, "")
	if err != nil {
		close(spawned)
		return fmt.Errorf("independent %s launch failed: %w", role, err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, proc.TerminateAndWait(2*time.Second))
		}
		if err != nil || role != reclaim.RoleWatchdog {
			proc.Close()
		}
	}()
	child.PID = proc.PID
	child.CreateTime100ns, _ = journal.ProcessCreateTime100ns(proc.PID)
	if child.CreateTime100ns <= 0 {
		close(spawned)
		return fmt.Errorf("cannot verify %s creation time", role)
	}
	if role == reclaim.RoleWatchdog && h.broker != nil {
		if err := h.broker.BindWatchdog(ctx, child); err != nil {
			close(spawned)
			return err
		}
	}
	close(spawned)
	wait, cancel := context.WithCancel(ctx)
	defer cancel()
	exited := make(chan error, 1)
	go func() { exited <- prociso.WaitProcessExit(wait, child.PID, uint64(child.CreateTime100ns)) }()
	select {
	case err := <-ready:
		if err != nil {
			return err
		}
	case err := <-exited:
		return fmt.Errorf("%s exited before readiness: %v", role, err)
	case <-ctx.Done():
		return fmt.Errorf("%s readiness: %w", role, ctx.Err())
	}
	if role == reclaim.RoleWatchdog {
		h.watchdog = child
		h.watchdogProcess = proc
		h.watchdogBound = bound
		h.heartbeatServer = srv
	} else {
		h.brokerID = child
		h.brokerEndpoint = access.Endpoint
		h.broker, err = reclaim.DialBroker(ctx, *access, false)
		access.AgentTicket = ""
	}
	return err
}

func (h *cliHostOps) awaitWatchdogBinding(ctx context.Context) error {
	if exited, err := h.watchdogProcess.Wait(0); err != nil || exited {
		return errors.Join(errors.New("watchdog unavailable before desktop handoff"), err)
	}
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case err := <-h.watchdogBound:
		if err != nil {
			return fmt.Errorf("watchdog WAL binding receipt: %w", err)
		}
	case <-timer.C:
		return errors.New("watchdog did not confirm current session WAL")
	case <-ctx.Done():
		return ctx.Err()
	}
	if exited, err := h.watchdogProcess.Wait(0); err != nil || exited {
		return errors.Join(errors.New("watchdog exited during session binding"), err)
	}
	return nil
}

func (h *cliHostOps) ArmWatchdogAndBroker(parent context.Context) error {
	ctx, cancel := context.WithTimeout(parent, 8*time.Second)
	defer cancel()
	var access reclaim.BrokerAccess
	mode := strings.ToLower(strings.TrimSpace(h.reclaimMode))
	if mode == "tier-a" || mode == "auto" {
		if err := h.startHelper(ctx, reclaim.RoleRMBroker, &access); err != nil {
			return err
		}
	}
	if err := h.startHelper(ctx, reclaim.RoleWatchdog, &access); err != nil {
		if h.broker != nil {
			_ = h.broker.CloseSession(ctx)
		}
		return err
	}
	return h.armSoftExit()
}

func (h *cliHostOps) monitorBroker() {
	ctx, stop := context.WithCancel(context.Background())
	h.stopMonitor = stop
	h.monitorDone = make(chan struct{})
	go func() {
		defer close(h.monitorDone)
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				probe, cancel := context.WithTimeout(context.Background(), time.Second)
				err := h.broker.Ping(probe)
				cancel()
				if err != nil {
					select {
					case h.events <- supervisor.PromptEvent{Kind: "broker_lost"}:
					case <-ctx.Done():
					}
					return
				}
			}
		}
	}()
}

func (h *cliHostOps) stopBrokerMonitor() {
	if h.stopMonitor != nil {
		h.stopMonitor()
		<-h.monitorDone
		h.stopMonitor = nil
	}
}

func (h *cliHostOps) stopStalledBroker() error {
	if h.brokerID.PID == 0 {
		return nil
	}
	return prociso.TerminateProcessByIdentity(h.brokerID.PID, h.brokerID.CreateTime100ns, 2*time.Second)
}

// Only a pinned bootstrap grants termination authority. Out-of-process
// recovery must not turn a PID read from disk into a kill request. Once the
// two owners exit, the broker's independent orphan timer bounds this wait.
func (h *cliHostOps) fenceBroker(ctx context.Context, j *journal.SessionJournal) error {
	if h.brokerID.PID != 0 {
		if j.RMBroker != h.brokerID || j.RMBrokerEndpoint != h.brokerEndpoint {
			return errors.New("broker session binding changed")
		}
		return h.stopStalledBroker()
	}
	if j.CrossedBoot() || j.RMBroker.PID == 0 {
		return nil
	}
	return waitIdentityExit(ctx, j.RMBroker.PID, j.RMBroker.CreateTime100ns, 4*time.Second, fmt.Sprintf("broker %q still running; will not race RM restart", j.RMBrokerEndpoint))
}

func (h *cliHostOps) restore(ctx context.Context, store *journal.Store, j *journal.SessionJournal, owner string, bypass bool) error {
	if j.Reclaim.Tier == reclaim.TierARM {
		if h.broker != nil && (j.RMBroker != h.brokerID || j.RMBrokerEndpoint != h.brokerEndpoint) {
			return errors.New("cannot restart a different broker session")
		}
		call, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		broker := h.broker
		if bypass {
			broker = nil
		}
		if err := reclaim.RestartWithBroker(call, store, j, broker); err != nil {
			return err
		}
		if j.BrokerLost {
			// Fence a late shutdown/restart before running the fallback dedup scan.
			if err := h.fenceBroker(ctx, j); err != nil {
				return err
			}
		}
	}
	// A crash while posting WM_CLOSE can leave delivery unknown. Let the
	// existing grace window expire before making the final liveness decision.
	retry, stop := context.WithTimeout(ctx, 8*time.Second)
	defer stop()
	for {
		err := recoverJournalItems(store, j, h.dataRoot, owner, h.authImages)
		if !errors.Is(err, reclaim.ErrClosePending) {
			return err
		}
		select {
		case <-retry.Done():
			return errors.Join(err, retry.Err())
		case <-time.After(time.Second):
		}
	}
}
