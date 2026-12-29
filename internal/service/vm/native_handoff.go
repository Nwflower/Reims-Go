package vm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/lifecycle"
	"github.com/Nwflower/reims-go/internal/nativemode/handoff"
	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/internal/nativemode/prociso"
	"github.com/Nwflower/reims-go/internal/nativemode/reclaim"
)

func discoverNativeHost(self string) (string, error) {
	suffix := ""
	if runtime.GOOS == "windows" {
		// Only the running desktop image implements the trusted single-PE
		// roles. Preserve standalone host discovery for other callers.
		if exe, err := os.Executable(); err == nil && self == exe && reclaim.ValidateDesktopPath(self) == nil {
			return self, nil
		}
		suffix = ".exe"
	}
	for _, name := range []string{"reims-host", "reims-native-agent"} {
		path := filepath.Join(filepath.Dir(self), name+suffix)
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("invalid native host at %s", path)
		}
		return path, nil
	}
	return "", fmt.Errorf("native host unavailable in %s", filepath.Dir(self))
}

// NativeHandoffRequest configures a cold-start handoff from the desktop shell
// or CLI to the installed standalone host.
type NativeHandoffRequest struct {
	target           *driver.VMRef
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
	desktopExecutable func() (string, error)
	gate              *handoff.LaunchGate
	lc                *lifecycle.Service
}

// NewNativeHandoffService binds a LaunchGate to the driver-routed lifecycle.Service.
func NewNativeHandoffService(gate *handoff.LaunchGate, lc *lifecycle.Service) *NativeHandoffService {
	if gate == nil {
		gate = &handoff.LaunchGate{}
	}
	return &NativeHandoffService{gate: gate, lc: lc, desktopExecutable: os.Executable}
}

// HandoffToNativeAgent freezes new launches, drains in-flight starts,
// re-enumerates every registered driver via lifecycle.Service.List (failing
// closed on any enumeration error or active/unknown VM), emits a single-use
// HandoffProof, spawns the detached host, waits for its authenticated
// same-user IPC "overlay_ready" ACK, and commits shell exit (rolling back both
// the spawned Agent and proof on any failure or cancellation).
func (s *NativeHandoffService) HandoffToNativeAgent(ctx context.Context, req NativeHandoffRequest) error {
	if s == nil || s.lc == nil {
		return errors.New("native handoff service requires lifecycle.Service")
	}
	if strings.TrimSpace(req.DataRoot) == "" ||
		strings.TrimSpace(req.VMMExe) == "" || strings.TrimSpace(req.ConfigPath) == "" {
		return errors.New("native handoff requires data_root, vmm_exe, and config_path")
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
			// A job-bound parent can still launch independently. The default
			// spawner verifies the suspended child's job membership before resume.
			_, err := prociso.IsCurrentProcessInJob()
			return err
		}
	}

	selfPID := uint32(os.Getpid())
	selfCT, ok := journal.ProcessCreateTime100ns(selfPID)
	if !ok || selfCT <= 0 {
		return fmt.Errorf("failed to resolve current process creation time (pid=%d)", selfPID)
	}

	var launchedProc *prociso.ManagedProcess
	var identity journal.ProcessIdentity
	var abortErr error
	freeze := req.FreezeNewStarts
	if freeze == nil {
		freeze = s.gate.FreezeAndDrain
	}
	defer func() {
		if launchedProc != nil {
			launchedProc.Close()
		}
	}()

	err := s.gate.ExecuteHandoff(ctx, handoff.GateDeps{
		FreezeNewStarts: func() (func(), error) {
			unfreeze, err := freeze()
			return func() {
				if unfreeze != nil && !errors.Is(abortErr, ErrAgentTerminationUnconfirmed) {
					unfreeze()
				}
			}, err
		},
		DataRoot:             req.DataRoot,
		WailsPID:             selfPID,
		WailsCreateTime100ns: selfCT,
		Store:                journal.NewStore(req.DataRoot),
		ListAllVMs: func(lCtx context.Context) ([]driver.VMListItem, error) {
			items, err := ListItems(lCtx, s.lc)
			active, probeErr := s.lc.HasActiveSessions(lCtx)
			if err != nil || probeErr != nil {
				return nil, errors.Join(err, probeErr)
			}
			if active {
				return nil, handoff.ErrActiveVMExists
			}
			if req.target != nil && !slices.ContainsFunc(items, func(vm driver.VMListItem) bool {
				return driver.NewVMRef(vm.DriverID, vm.Name) == *req.target && vm.Dir == req.VMDir && vm.State == "stopped" &&
					!vm.Headless && driver.HasCapability(vm.Capabilities, driver.CapNativeDisplay)
			}) {
				return nil, fmt.Errorf("native target %s changed during handoff", req.target.Key())
			}
			return items, err
		},
		CheckIndependentSurvival: indepFn,
		LaunchAgentAndWaitOverlay: func(aCtx context.Context, proofPath string) error {
			self, err := s.desktopExecutable()
			if err != nil {
				return err
			}
			if strings.TrimSpace(req.AgentExe) == "" {
				req.AgentExe, err = discoverNativeHost(self)
				if err != nil {
					return err
				}
			}
			desktopArgs, err := desktopRelaunchArgs(self)
			if err != nil {
				return err
			}
			tickets := journal.NewTicketStore(ackWait + 5*time.Second)
			ackTok, err := tickets.Issue()
			if err != nil {
				return err
			}
			ackCommitted := make(chan error, 1)
			spawned := make(chan struct{})
			epName := fmt.Sprintf("reims-handoff-ack-%d-%d", selfPID, time.Now().UnixNano())
			ackSrv, err := prociso.NewLocalIPCServer(epName, tickets, func(peer prociso.PeerIdentity, ipcReq prociso.IPCRequest) prociso.IPCResponse {
				<-spawned
				if ipcReq.Method != "overlay_ready" || !prociso.MatchesProcess(peer.PID, identity) {
					err := errors.New("expected overlay_ready from the launched agent")
					select {
					case ackCommitted <- err:
					default:
					}
					return prociso.IPCResponse{Error: err.Error()}
				}
				return prociso.IPCResponse{OK: true, OnDelivery: func(err error) {
					select {
					case ackCommitted <- err:
					default:
					}
				}}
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
			agentArgs = append(agentArgs, desktopArgs...)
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
			launchedProc = proc
			if proc != nil {
				identity.PID = proc.PID
				identity.CreateTime100ns, _ = journal.ProcessCreateTime100ns(proc.PID)
			}
			close(spawned)
			if err != nil {
				return fmt.Errorf("spawn native host: %w", err)
			}
			if identity.PID == 0 || identity.CreateTime100ns <= 0 {
				return errors.New("could not verify launched agent identity")
			}
			waitCtx, cancel := context.WithCancel(aCtx)
			exitedCh := make(chan error, 1)
			go func() {
				exitedCh <- prociso.WaitProcessExit(waitCtx, identity.PID, uint64(identity.CreateTime100ns))
			}()
			return WaitForAgentACK(aCtx, ackCommitted, exitedCh, cancel, ackWait)
		},
		AbortLaunchedAgent: func(ctx context.Context) error {
			if launchedProc != nil {
				abortErr = abortNativeAgent(ctx, req.DataRoot, launchedProc, identity)
			}
			return abortErr
		},
		CommitWailsQuit: func() error {
			if err := checkAgentRunning(launchedProc); err != nil {
				return fmt.Errorf("%w: %v", handoff.ErrAgentLaunchUnconfirmed, err)
			}
			return req.CommitShellQuit()
		},
	})
	if abortErr != nil {
		return errors.Join(err, fmt.Errorf("roll back native agent: %w", abortErr))
	}
	return err
}

func desktopRelaunchArgs(self string) ([]string, error) {
	if err := reclaim.ValidateDesktopPath(self); err != nil {
		fmt.Fprintf(os.Stderr, "native handoff: automatic desktop relaunch disabled: %v\n", err)
		return nil, nil
	}
	digest, err := reclaim.HashFileSHA256(self)
	if err != nil {
		return nil, fmt.Errorf("hash desktop for trusted relaunch: %w", err)
	}
	return []string{"--wails-exe", self, "--wails-sha256", digest}, nil
}

// WaitForAgentACK joins the process waiter before returning. Only cancellation
// initiated after a delivered ACK permits the gate's final liveness check.
func WaitForAgentACK(ctx context.Context, ack, exited <-chan error, cancel context.CancelFunc, limit time.Duration) error {
	timer := time.NewTimer(limit)
	defer timer.Stop()
	defer cancel()
	failure := func(err error) error {
		if err != nil {
			return fmt.Errorf("wait for native agent: %w", err)
		}
		return errors.New("native agent exited before handoff commit")
	}
	select {
	case err := <-ack:
		select {
		case werr := <-exited:
			return failure(werr)
		default:
		}
		cancel()
		if werr := <-exited; !errors.Is(werr, context.Canceled) {
			return failure(werr)
		}
		if err != nil {
			return fmt.Errorf("overlay ACK delivery: %w", err)
		}
		return ctx.Err()
	case werr := <-exited:
		return failure(werr)
	case <-ctx.Done():
		cancel()
		<-exited
		return ctx.Err()
	case <-timer.C:
		cancel()
		<-exited
		return fmt.Errorf("timed out waiting %s for native host overlay_ready ACK", limit)
	}
}

func checkAgentRunning(proc *prociso.ManagedProcess) error {
	exited, err := proc.Wait(0)
	if err != nil {
		return err
	}
	if exited {
		return errors.New("native agent exited before handoff commit")
	}
	return nil
}
