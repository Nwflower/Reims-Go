package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/linux/vmmdriver"
	"github.com/Nwflower/reims-go/internal/nativemode/budget"
	"github.com/Nwflower/reims-go/internal/nativemode/handoff"
	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/internal/nativemode/overlay"
	"github.com/Nwflower/reims-go/internal/nativemode/prociso"
	"github.com/Nwflower/reims-go/internal/nativemode/reclaim"
	"github.com/Nwflower/reims-go/internal/nativemode/supervisor"
	"github.com/Nwflower/reims-go/internal/nativemode/vmmadapter"
	"github.com/Nwflower/reims-go/pkg/atomicfile"
)

type agentIPCRecord struct {
	Endpoint             string `json:"endpoint"`
	Ticket               string `json:"ticket"`
	AgentPID             uint32 `json:"agent_pid"`
	AgentCreateTime100ns int64  `json:"agent_create_time_100ns"`
}

func agentIPCFilePath(dataRoot string) string {
	return filepath.Join(filepath.Clean(dataRoot), "native-mode", "agent-ipc.json")
}

func cmdProbeVMM(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("probe-vmm", flag.ContinueOnError)
	vmmExe := fs.String("vmm-exe", "", "path to reims-vmm executable")
	if err := fs.Parse(args); err != nil {
		return err
	}
	caps, err := vmmadapter.ProbeBinaryCapabilities(context.Background(), *vmmExe)
	if err != nil {
		return err
	}
	return writeJSON(out, map[string]any{
		"vmm_exe":      *vmmExe,
		"capabilities": caps,
	})
}

func cmdValidateCorpus(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("validate-corpus", flag.ContinueOnError)
	path := fs.String("file", "", "path to versioned v1.5 JSONL corpus file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*path) == "" {
		return errors.New("--file is required")
	}
	f, err := os.Open(*path)
	if err != nil {
		return err
	}
	defer f.Close()
	hdr, entries, err := vmmadapter.ParseCorpus(f)
	if err != nil {
		return err
	}
	return writeJSON(out, map[string]any{
		"schema":          hdr.Schema,
		"version":         hdr.Version,
		"engine_contract": hdr.EngineContract,
		"entries":         len(entries),
		"valid":           true,
	})
}

func cmdHandoffCheck(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("handoff-check", flag.ContinueOnError)
	dataRoot := fs.String("data-root", "", "Reims data root directory")
	requireIndep := fs.Bool("require-independent", false, "require current process to be outside any outer Windows Job")
	if err := fs.Parse(args); err != nil {
		return err
	}
	root := strings.TrimSpace(*dataRoot)
	if root == "" {
		return errors.New("--data-root is required")
	}
	store := journal.NewStore(root)
	if err := store.CheckPreflightClean(); err != nil {
		return err
	}
	inJob, err := prociso.IsCurrentProcessInJob()
	if err != nil {
		return err
	}
	if *requireIndep && inJob {
		return prociso.ErrBreakawayDenied
	}
	return writeJSON(out, map[string]any{
		"preflight_clean": true,
		"in_outer_job":    inJob,
		"data_root":       root,
	})
}

type cliHostOps struct {
	dataRoot           string
	vmDir              string
	guestRAMMiB        uint64
	proof              handoff.HandoffProof
	reclaimMode        string
	wailsExe           string
	wailsSHA256        string
	authImages         map[string]string
	requireIndependent bool
	cancelRun          context.CancelFunc
	ipcSrv             *prociso.LocalIPCServer
	ipcRecordPath      string
	handoffAckPipe     string
	handoffAckTicket   string
}

func (h *cliHostOps) closeIPC() {
	if h.ipcRecordPath != "" {
		_ = os.Remove(h.ipcRecordPath)
		h.ipcRecordPath = ""
	}
	if h.ipcSrv != nil {
		h.ipcSrv.Close()
		h.ipcSrv = nil
	}
}

func (h *cliHostOps) CheckNoRunningVMs(context.Context) error {
	if h.proof.Nonce == "" || h.proof.WailsPID == 0 {
		return handoff.ErrUnauthorizedLaunch
	}
	return nil
}

func (h *cliHostOps) CheckIndependentSurvival(context.Context) error {
	if !h.requireIndependent {
		return nil
	}
	inJob, err := prociso.IsCurrentProcessInJob()
	if err != nil {
		return err
	}
	if inJob {
		return prociso.ErrBreakawayDenied
	}
	return nil
}

func (h *cliHostOps) ArmWatchdogAndBroker(context.Context) error {
	// Issue a long-lived single-use 256-bit soft-exit ticket and persist the
	// same-user 0600 endpoint+ticket record so Watchdog can deliver a real
	// authenticated soft_exit RPC on takeover (P0-3).
	tickets := journal.NewTicketStore(24 * time.Hour)
	softExitTicket, err := tickets.Issue()
	if err != nil {
		return fmt.Errorf("issue Agent soft-exit ticket: %w", err)
	}
	pid := uint32(os.Getpid())
	ct, _ := journal.ProcessCreateTime100ns(pid)
	ep := fmt.Sprintf("reims-native-agent-%d", pid)
	srv, err := prociso.NewLocalIPCServer(ep, tickets, func(_ prociso.PeerIdentity, req prociso.IPCRequest) prociso.IPCResponse {
		if req.Method == "soft_exit" && h.cancelRun != nil {
			h.cancelRun()
			return prociso.IPCResponse{OK: true}
		}
		return prociso.IPCResponse{OK: false, Error: "unsupported method"}
	})
	if err != nil {
		return fmt.Errorf("arm Agent soft-exit IPC: %w", err)
	}
	recPath := agentIPCFilePath(h.dataRoot)
	raw, err := json.MarshalIndent(agentIPCRecord{
		Endpoint:             srv.Endpoint(),
		Ticket:               softExitTicket,
		AgentPID:             pid,
		AgentCreateTime100ns: ct,
	}, "", "  ")
	if err != nil {
		srv.Close()
		return err
	}
	if err := os.MkdirAll(filepath.Dir(recPath), 0o700); err != nil {
		srv.Close()
		return err
	}
	if err := atomicfile.Write(recPath, raw, 0o600); err != nil {
		srv.Close()
		return fmt.Errorf("persist Agent soft-exit IPC record: %w", err)
	}
	h.ipcSrv = srv
	h.ipcRecordPath = recPath
	return nil
}

func (h *cliHostOps) DetachWailsAndWaitExit(ctx context.Context) error {
	// Notify the handing-off shell that our synchronous overlay is painted and
	// ready BEFORE waiting for shell exit.
	if ep := strings.TrimSpace(h.handoffAckPipe); ep != "" && strings.TrimSpace(h.handoffAckTicket) != "" {
		ackCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		c, err := prociso.DialLocalIPCContext(ackCtx, ep, h.handoffAckTicket)
		if err == nil {
			err = c.CallContext(ackCtx, "overlay_ready", nil, nil)
			_ = c.Close()
		}
		cancel()
		if err != nil {
			return fmt.Errorf("send handoff overlay_ready ACK: %w", err)
		}
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		alive, err := journal.ProcessAliveCheck(h.proof.WailsPID, h.proof.WailsCreateTime100ns)
		if err != nil {
			return fmt.Errorf("verify Wails pid=%d exit: %w", h.proof.WailsPID, err)
		}
		if !alive {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("handing-off Wails pid=%d did not exit within 10s", h.proof.WailsPID)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (h *cliHostOps) ReclaimHost(context.Context, *journal.SessionJournal) error {
	if h.reclaimMode == "none" {
		return nil
	}
	return fmt.Errorf("unsupported reclaim mode %q (only \"none\" is enabled in CLI run)", h.reclaimMode)
}

func (h *cliHostOps) SampleBudget(context.Context) budget.Result {
	return budget.Evaluate(budget.SampleHost(), h.guestRAMMiB, budget.DefaultPolicy(), time.Now())
}

func (h *cliHostOps) ApplyBestEffortTuning(_ context.Context, vmPID uint32, _ *journal.SessionJournal) error {
	if vmPID > 0 {
		_ = budget.SetProcessMemoryPriorityNormal(vmPID)
	}
	return nil
}

func (h *cliHostOps) RestoreDesktopFirst(shellWasExplorer bool) error {
	return prociso.EnsureExplorerShellIfExpected(shellWasExplorer)
}

func (h *cliHostOps) RestoreReclaimedHost(_ context.Context, j *journal.SessionJournal, _ bool) error {
	store := journal.NewStore(h.dataRoot)
	return recoverJournalItems(store, j, h.dataRoot, "agent", h.authImages)
}

func (h *cliHostOps) RelaunchWails(context.Context) error {
	if strings.TrimSpace(h.wailsExe) == "" {
		return nil
	}
	_, err := reclaim.LaunchAuthorizedImage(h.wailsExe, h.wailsSHA256)
	return err
}

func cmdRun(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	dataRoot := fs.String("data-root", "", "Reims data root directory")
	handoffProofPath := fs.String("handoff-proof", "", "path to single-use Wails handoff admission proof (required)")
	handoffAckPipe := fs.String("handoff-ack-pipe", "", "optional shell handoff ACK IPC endpoint")
	handoffAckTicket := fs.String("handoff-ack-ticket", "", "optional 256-bit handoff ACK ticket")
	vmName := fs.String("vm-name", "", "VM name")
	vmDir := fs.String("vm-dir", "", "VM working directory")
	vmmExe := fs.String("vmm-exe", "", "path to reims-vmm executable")
	vmmSHA256 := fs.String("vmm-sha256", "", "optional 64-hex SHA-256 of --vmm-exe (mandatory with --load-state)")
	configPath := fs.String("config", "", "path to reims-vmm.json")
	nativeFS := fs.Bool("native-fullscreen", true, "request borderless native fullscreen")
	exitHotkey := fs.String("exit-hotkey", "Ctrl+Shift+F12", "native exit menu hotkey")
	prefaultMiB := fs.Int("prefault-limit-mib", 0, "optional prefault limit in MiB")
	loadState := fs.String("load-state", "", "optional snapshot path to restore")
	saveState := fs.String("save-state-on-exit", "", "optional snapshot path to save on exit")
	reclaimMode := fs.String("reclaim-mode", "none", "host reclaim mode (none)")
	requireIndep := fs.Bool("require-independent", true, "fail preflight if agent is still inside an outer Windows Job")
	wailsExe := fs.String("wails-exe", "", "optional trusted Wails executable to relaunch")
	wailsSHA := fs.String("wails-sha256", "", "expected 64-hex SHA-256 of --wails-exe")
	manifestPath := fs.String("authorized-manifest", "", "optional trusted relaunch manifest")
	if err := fs.Parse(args); err != nil {
		return err
	}
	root := strings.TrimSpace(*dataRoot)
	if root == "" || strings.TrimSpace(*vmmExe) == "" || strings.TrimSpace(*configPath) == "" {
		return errors.New("--data-root, --vmm-exe, and --config are required")
	}

	// P0-3: Reject any unauthorized launch lacking a valid single-use Wails handoff proof!
	proof, err := handoff.ConsumeHandoffProof(*handoffProofPath, root)
	if err != nil {
		return err
	}

	rawCfg, err := os.ReadFile(*configPath)
	if err != nil {
		return fmt.Errorf("read VM config %s: %w", *configPath, err)
	}
	var vmCfg vmmdriver.VMConfig
	if err := json.Unmarshal(rawCfg, &vmCfg); err != nil {
		return fmt.Errorf("parse VM config: %w", err)
	}
	if strings.TrimSpace(*vmName) != "" {
		vmCfg.Name = *vmName
	}
	if vmCfg.Name == "" {
		vmCfg.Name = "native-vm"
	}
	dir := strings.TrimSpace(*vmDir)
	if dir == "" {
		dir = filepath.Dir(*configPath)
	}
	var authImages map[string]string
	if mp := strings.TrimSpace(*manifestPath); mp != "" {
		m, err := reclaim.LoadAuthorizedManifest(mp)
		if err != nil {
			return err
		}
		authImages = m.Images
	}

	job, err := prociso.NewRuntimeJob()
	if err != nil {
		return err
	}
	defer job.Close()

	runCtx, cancelRun := context.WithCancel(context.Background())
	defer cancelRun()

	events := make(chan supervisor.PromptEvent, 32)
	// P1-3 & P1-6: Always require real overlay with synchronously captured immutable SessionGen!
	wm, err := overlay.StartWindowManagerWithEvents(func(ev overlay.ActionEvent) {
		select {
		case events <- supervisor.PromptEvent{Kind: "action", SessionGen: ev.SessionGen, Action: ev.Action}:
		default:
		}
	})
	if err != nil {
		return err
	}
	defer wm.Close()

	adapter := vmmadapter.New(vmmadapter.Config{
		VMConfig:   vmCfg,
		VMDir:      dir,
		VMMPath:    *vmmExe,
		RuntimeJob: job,
		NativeOpts: vmmadapter.NativeLaunchOptions{
			NativeFullscreen:     *nativeFS,
			ExitHotkey:           *exitHotkey,
			PrefaultLimitMiB:     *prefaultMiB,
			LoadStatePath:        *loadState,
			SaveStateOnExitPath:  *saveState,
			ExpectedBinarySHA256: *vmmSHA256,
		},
		PromptSink: events,
	})
	defer adapter.Close()

	guestRAM := uint64(vmCfg.MemoryMiB)
	if guestRAM == 0 {
		guestRAM = 1024
	}
	hostOps := &cliHostOps{
		dataRoot:           root,
		vmDir:              dir,
		guestRAMMiB:        guestRAM,
		proof:              proof,
		reclaimMode:        *reclaimMode,
		wailsExe:           *wailsExe,
		wailsSHA256:        *wailsSHA,
		authImages:         authImages,
		requireIndependent: *requireIndep,
		cancelRun:          cancelRun,
		handoffAckPipe:     *handoffAckPipe,
		handoffAckTicket:   *handoffAckTicket,
	}
	defer hostOps.closeIPC()

	sup := supervisor.New(supervisor.Config{
		VMName:           vmCfg.Name,
		DriverID:         vmmdriver.DriverID,
		ShellWasExplorer: prociso.HasExplorerShell(),
		Store:            journal.NewStore(root),
		Runtime:          adapter,
		Host:             hostOps,
		Overlay:          wm,
		Events:           events,
	})
	runErr := sup.Run(runCtx)
	_ = writeJSON(out, map[string]any{
		"vm_name":     vmCfg.Name,
		"final_state": sup.State(),
		"history":     sup.History(),
		"probed_caps": adapter.LastProbedCaps(),
		"hello_caps":  adapter.LastHelloCapabilities(),
		"ok":          runErr == nil,
	})
	return runErr
}
