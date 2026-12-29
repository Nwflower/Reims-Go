package hostcli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/internal/nativemode/overlay"
	"github.com/Nwflower/reims-go/internal/nativemode/prociso"
	"github.com/Nwflower/reims-go/internal/nativemode/reclaim"
	"github.com/Nwflower/reims-go/internal/nativemode/supervisor"
)

func cmdWatchdogTakeover(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("watchdog-takeover", flag.ContinueOnError)
	dataRoot := fs.String("data-root", "", "Reims data root directory")
	manifestPath := fs.String("authorized-manifest", "", "optional trusted relaunch manifest")
	agentPipe := fs.String("agent-pipe", "", "optional Agent IPC endpoint for 1s soft-exit")
	agentTicket := fs.String("agent-ticket", "", "optional 256-bit IPC ticket for soft-exit")
	wailsExe := fs.String("wails-exe", "", "optional trusted Wails executable path to relaunch")
	wailsSHA256 := fs.String("wails-sha256", "", "expected 64-hex SHA-256 of --wails-exe")
	if err := fs.Parse(args); err != nil {
		return err
	}
	root := strings.TrimSpace(*dataRoot)
	if root == "" {
		return errors.New("--data-root is required")
	}
	store := journal.NewStore(root)
	var authImages map[string]string
	if mp := strings.TrimSpace(*manifestPath); mp != "" {
		m, err := reclaim.LoadAuthorizedManifest(mp)
		if err != nil {
			return err
		}
		authImages = m.Images
	}

	// Pre-read and validate ownership + recovery need BEFORE ever signaling or
	// terminating a target Agent PID (P0-4 takeover order safety).
	preJ, exists, err := store.Load()
	if err != nil {
		return err
	}
	if !exists || !preJ.NeedsRecovery() {
		return writeJSON(out, map[string]any{
			"takeover_completed": false,
			"reason":             "nothing_to_recover",
		})
	}
	// Enforce the exact same fail-closed owner & Windows TS Session check BEFORE
	// sending any soft-exit signal or terminating any process (P0-4).
	if err := preJ.VerifyOwner(); err != nil {
		return err
	}
	h := &cliHostOps{dataRoot: root, wailsExe: *wailsExe, wailsSHA256: *wailsSHA256, authImages: authImages}
	wd := h.newWatchdog(preJ.Agent, *agentPipe, *agentTicket, false)
	if err := wd.TakeoverHungAgent(context.Background()); err != nil {
		return err
	}
	return writeJSON(out, map[string]any{
		"takeover_completed": true,
		"explorer_present":   prociso.HasExplorerShell(),
	})
}

func (h *cliHostOps) newWatchdog(agentID journal.ProcessIdentity, agentPipe, agentTicket string, bound bool) *supervisor.Watchdog {
	root := h.dataRoot
	store := journal.NewStore(root)
	return &supervisor.Watchdog{
		Store: store,
		Ops: supervisor.WatchdogOps{
			SendSoftExit: func(ctx context.Context) (bool, error) {
				if agentID.PID == 0 {
					// If session.lock is held by an unknown/unrecorded PID, NEVER claim exited!
					probeLock, lErr := store.TryAcquireSessionLock()
					if lErr != nil {
						return false, fmt.Errorf("session_lock held while journal.Agent.PID==0: %w", lErr)
					}
					probeLock.Release()
					return true, nil
				}
				if agentID.CreateTime100ns <= 0 {
					return false, fmt.Errorf("journal.Agent pid=%d lacks create_time_100ns", agentID.PID)
				}
				live, err := journal.ProcessAliveCheck(agentID.PID, agentID.CreateTime100ns)
				if err != nil {
					return false, errors.Join(prociso.ErrIPCUnauthorized, err)
				}
				if !live {
					return true, nil
				}
				if !bound {
					// Standalone watchdog-takeover is never authorized to force-terminate
					// an alive supervisor, even if IPC is unavailable or fails transiently;
					// only the bound daemon watchdog owns hung-supervisor termination.
					return false, fmt.Errorf("%w: active supervisor pid=%d is still alive and caller is unbound", prociso.ErrIPCUnauthorized, agentID.PID)
				}
				// Bound watchdog verifies the recorded endpoint before requesting soft-exit.
				raw, readErr := os.ReadFile(agentIPCFilePath(root))
				var rec agentIPCRecord
				if readErr == nil && json.Unmarshal(raw, &rec) == nil && rec.AgentPID == agentID.PID &&
					rec.AgentCreateTime100ns == agentID.CreateTime100ns && rec.Endpoint != "" && rec.Ticket != "" {
					if (agentPipe != "" && agentPipe != rec.Endpoint) || (agentTicket != "" && agentTicket != rec.Ticket) {
						return false, prociso.ErrIPCUnauthorized
					}
					err = requestSoftExit(ctx, rec, agentID)
					if errors.Is(err, prociso.ErrIPCUnauthorized) {
						return false, err
					}
				}
				// Wait up to soft-exit deadline using kernel process wait.
				if waitErr := waitIdentityExit(ctx, agentID.PID, agentID.CreateTime100ns, 0, ""); waitErr != nil {
					return false, errors.Join(err, waitErr)
				}
				return true, nil
			},
			TerminateAgentWait: func(_ context.Context, timeout time.Duration) error {
				if agentID.PID == 0 {
					return errors.New("cannot terminate active session owner with journal.Agent.PID==0")
				}
				return prociso.TerminateProcessByIdentity(agentID.PID, agentID.CreateTime100ns, timeout)
			},
			WaitVMMExit: func(ctx context.Context, pid uint32, ct int64, timeout time.Duration) error {
				return waitIdentityExit(ctx, pid, ct, timeout, fmt.Sprintf("VMM pid=%d still alive after %s", pid, timeout))
			},
			RestoreDesktopFirst: prociso.EnsureExplorerShellIfExpected,
			RestoreHostWAL: func(ctx context.Context, st *journal.Store, j *journal.SessionJournal) error {
				return h.restore(ctx, st, j, "watchdog", j.BrokerLost)
			},
			RelaunchWails: h.RelaunchWails,
		},
	}
}

func requestSoftExit(ctx context.Context, rec agentIPCRecord, agent journal.ProcessIdentity) error {
	c, err := prociso.DialProcessIPC(ctx, rec.Endpoint, rec.Ticket, agent)
	if err != nil {
		return fmt.Errorf("soft-exit handshake: %w", err)
	}
	defer c.Close()
	if err := c.CallContext(ctx, "soft_exit", nil, nil); err != nil {
		var rejected prociso.RPCRejection
		if errors.As(err, &rejected) {
			return fmt.Errorf("%w: soft_exit rejected: %v", prociso.ErrIPCUnauthorized, err)
		}
		return fmt.Errorf("soft_exit RPC: %w", err)
	}
	return nil
}

func cmdIPCProbe(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("ipc-probe", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	inJob, err := prociso.IsCurrentProcessInJob()
	if err != nil {
		return err
	}
	job, err := prociso.NewRuntimeJob()
	if err != nil {
		return err
	}
	defer job.Close()

	tickets := journal.NewTicketStore(30 * time.Second)
	endpoint := fmt.Sprintf("reims-nm-probe-%d-%d", os.Getpid(), time.Now().UnixNano())
	srv, err := prociso.NewLocalIPCServer(endpoint, tickets, func(peer prociso.PeerIdentity, req prociso.IPCRequest) prociso.IPCResponse {
		b, _ := json.Marshal(map[string]any{"peer_pid": peer.PID, "method": req.Method})
		return prociso.IPCResponse{OK: true, Result: b}
	})
	if err != nil {
		return err
	}
	defer srv.Close()

	tok, err := tickets.Issue()
	if err != nil {
		return err
	}
	client, err := prociso.DialLocalIPC(srv.Endpoint(), tok)
	if err != nil {
		return err
	}
	defer client.Close()

	var resp map[string]any
	if err := client.Call("heartbeat", nil, &resp); err != nil {
		return err
	}
	_ = prociso.SpawnInRuntimeJob
	_ = prociso.SpawnDetachedIndependent
	_ = supervisor.New
	return writeJSON(out, map[string]any{
		"in_outer_job": inJob,
		"runtime_job":  true,
		"ipc_ok":       true,
		"response":     resp,
	})
}

func cmdOverlayCheck(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("overlay-check", flag.ContinueOnError)
	showMs := fs.Int("show-ms", 0, "optional milliseconds to display a live progress overlay card")
	if err := fs.Parse(args); err != nil {
		return err
	}
	dedup := overlay.NewHotkeyDeduplicator(250 * time.Millisecond)
	accepted := dedup.Accept(1, 1, "Ctrl+Shift+F", overlay.ChannelKeyboardHook)
	dupSuppressed := !dedup.Accept(1, 1, "Ctrl+Shift+F", overlay.ChannelEngineIPC)
	card := overlay.NewExitPromptCard("preview", overlay.SuspendOption{ParkSupported: true})
	escAct := card.HandleKey(overlay.KeyEscape)
	preCard := overlay.NewPreFrameEscapeCard("preview", "timeout", false)
	preEsc := preCard.HandleKey(overlay.KeyEscape)
	forceCard := overlay.NewForceConfirmCard("preview", "acpi_timeout")
	forceEsc := forceCard.HandleKey(overlay.KeyEscape)

	if *showMs > 0 {
		wm, err := overlay.StartWindowManager(nil)
		if err != nil {
			return err
		}
		if err := wm.UpdateSync(overlay.NewProgressCard("Reims 原生模式自检", "软件渲染 DirectWrite 零 DIB 遮罩验证中…", 75)); err != nil {
			wm.Close()
			return err
		}
		time.Sleep(time.Duration(*showMs) * time.Millisecond)
		_ = wm.UpdateSync(overlay.CardState{Mode: overlay.ModeHidden})
		wm.Close()
	} else {
		_ = overlay.StartWindowManager
		_ = overlay.ReleaseHeldModifiers
	}
	return writeJSON(out, map[string]any{
		"hotkey_accepted":       accepted,
		"hotkey_dup_suppressed": dupSuppressed,
		"exit_esc_action":       escAct,
		"pre_frame_esc_action":  preEsc,
		"force_esc_action":      forceEsc,
	})
}
