package vm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/lifecycle"
	"github.com/Nwflower/reims-go/internal/nativemode/handoff"
	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/internal/nativemode/prociso"
)

// NativeHandoffRequest configures a cold-start handoff from the desktop shell
// or CLI to the standalone zero-WebView2 reims-native-agent binary.
type NativeHandoffRequest struct {
	DataRoot         string
	AgentExe         string
	VMName           string
	VMDir            string
	VMMExe           string
	VMMSHA256        string
	ConfigPath       string
	ExitHotkey       string
	OverlayAckWait   time.Duration
	FreezeNewStarts  func() (unfreeze func(), err error)
	CommitShellQuit  func() error
	SpawnAgent       func(exe string, args []string, workDir string) (*prociso.ManagedProcess, error)
	CheckIndependent func(ctx context.Context) error
}

// NativeHandoffService coordinates atomic v1.5 §2.1 cold-start handoff across
// all registered drivers in lifecycle.Service.
type NativeHandoffService struct {
	gate *handoff.LaunchGate
	lc   *lifecycle.Service
}

// NewNativeHandoffService binds a LaunchGate to the driver-routed lifecycle.Service.
func NewNativeHandoffService(gate *handoff.LaunchGate, lc *lifecycle.Service) *NativeHandoffService {
	if gate == nil {
		gate = &handoff.LaunchGate{}
	}
	return &NativeHandoffService{gate: gate, lc: lc}
}

// HandoffToNativeAgent freezes new launches, drains in-flight starts,
// re-enumerates every registered driver via lifecycle.Service.List (failing
// closed on any enumeration error or active/unknown VM), emits a single-use
// HandoffProof, spawns detached reims-native-agent, waits for its authenticated
// same-user IPC "overlay_ready" ACK, and commits shell exit (rolling back both
// the spawned Agent and proof on any failure or cancellation).
func (s *NativeHandoffService) HandoffToNativeAgent(ctx context.Context, req NativeHandoffRequest) error {
	if s == nil || s.lc == nil {
		return errors.New("native handoff service requires lifecycle.Service")
	}
	if strings.TrimSpace(req.DataRoot) == "" || strings.TrimSpace(req.AgentExe) == "" ||
		strings.TrimSpace(req.VMMExe) == "" || strings.TrimSpace(req.ConfigPath) == "" {
		return errors.New("native handoff requires data_root, agent_exe, vmm_exe, and config_path")
	}
	if req.CommitShellQuit == nil {
		return errors.New("native handoff requires CommitShellQuit callback")
	}
	ackWait := req.OverlayAckWait
	if ackWait <= 0 {
		ackWait = 10 * time.Second
	}
	spawnFn := req.SpawnAgent
	if spawnFn == nil {
		spawnFn = prociso.SpawnDetachedIndependent
	}
	indepFn := req.CheckIndependent
	if indepFn == nil {
		indepFn = func(context.Context) error {
			inJob, err := prociso.IsCurrentProcessInJob()
			if err != nil {
				return err
			}
			if inJob {
				return prociso.ErrBreakawayDenied
			}
			return nil
		}
	}

	selfPID := uint32(os.Getpid())
	selfCT, ok := journal.ProcessCreateTime100ns(selfPID)
	if !ok || selfCT <= 0 {
		return fmt.Errorf("failed to resolve current process creation time (pid=%d)", selfPID)
	}

	var procMu sync.Mutex
	var launchedProc *prociso.ManagedProcess

	return s.gate.ExecuteHandoff(ctx, handoff.GateDeps{
		FreezeNewStarts:      req.FreezeNewStarts,
		DataRoot:             req.DataRoot,
		WailsPID:             selfPID,
		WailsCreateTime100ns: selfCT,
		Store:                journal.NewStore(req.DataRoot),
		ListAllVMs: func(lCtx context.Context) ([]driver.VMListItem, error) {
			vms, err := s.lc.List(lCtx)
			if err != nil {
				return nil, err
			}
			items := make([]driver.VMListItem, 0, len(vms))
			for _, v := range vms {
				items = append(items, driver.VMListItem{
					DriverID: v.DriverID,
					Name:     v.Name,
					State:    v.State,
				})
			}
			return items, nil
		},
		CheckIndependentSurvival: indepFn,
		LaunchAgentAndWaitOverlay: func(aCtx context.Context, proofPath string) error {
			tickets := journal.NewTicketStore(ackWait + 5*time.Second)
			ackTok, err := tickets.Issue()
			if err != nil {
				return err
			}
			ackCh := make(chan struct{}, 1)
			epName := fmt.Sprintf("reims-handoff-ack-%d-%d", selfPID, time.Now().UnixNano())
			ackSrv, err := prociso.NewLocalIPCServer(epName, tickets, func(_ prociso.PeerIdentity, ipcReq prociso.IPCRequest) prociso.IPCResponse {
				if ipcReq.Method == "overlay_ready" {
					select {
					case ackCh <- struct{}{}:
					default:
					}
					return prociso.IPCResponse{OK: true}
				}
				return prociso.IPCResponse{OK: false, Error: "unknown method"}
			})
			if err != nil {
				return fmt.Errorf("start handoff ACK IPC: %w", err)
			}
			defer ackSrv.Close()

			agentArgs := []string{
				"run",
				"--data-root", req.DataRoot,
				"--handoff-proof", proofPath,
				"--handoff-ack-pipe", ackSrv.Endpoint(),
				"--handoff-ack-ticket", ackTok,
				"--vmm-exe", req.VMMExe,
				"--config", req.ConfigPath,
			}
			if strings.TrimSpace(req.VMName) != "" {
				agentArgs = append(agentArgs, "--vm-name", req.VMName)
			}
			if strings.TrimSpace(req.VMDir) != "" {
				agentArgs = append(agentArgs, "--vm-dir", req.VMDir)
			}
			if strings.TrimSpace(req.VMMSHA256) != "" {
				agentArgs = append(agentArgs, "--vmm-sha256", req.VMMSHA256)
			}
			if strings.TrimSpace(req.ExitHotkey) != "" {
				agentArgs = append(agentArgs, "--exit-hotkey", req.ExitHotkey)
			}

			proc, err := spawnFn(req.AgentExe, agentArgs, req.VMDir)
			if err != nil {
				return fmt.Errorf("spawn reims-native-agent: %w", err)
			}
			procMu.Lock()
			launchedProc = proc
			procMu.Unlock()

			timer := time.NewTimer(ackWait)
			defer timer.Stop()
			select {
			case <-ackCh:
				return nil
			case <-aCtx.Done():
				return aCtx.Err()
			case <-timer.C:
				return fmt.Errorf("timed out waiting %s for reims-native-agent overlay_ready ACK", ackWait)
			}
		},
		AbortLaunchedAgent: func(context.Context) error {
			procMu.Lock()
			proc := launchedProc
			launchedProc = nil
			procMu.Unlock()
			if proc == nil {
				return nil
			}
			defer proc.Close()
			return proc.TerminateAndWait(3 * time.Second)
		},
		CommitWailsQuit: req.CommitShellQuit,
	})
}
