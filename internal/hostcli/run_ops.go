package hostcli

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

	"github.com/Nwflower/reims-go/internal/linux/vmmproto"
	"github.com/Nwflower/reims-go/internal/nativemode/budget"
	"github.com/Nwflower/reims-go/internal/nativemode/handoff"
	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/internal/nativemode/overlay"
	"github.com/Nwflower/reims-go/internal/nativemode/prociso"
	"github.com/Nwflower/reims-go/internal/nativemode/qemuadapter"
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
	vmmExe := fs.String("vmm-exe", "", "path to fyrun executable")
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
	brokerEndpoint     string
	dataRoot           string
	vmDir              string
	guestRAMMiB        uint64
	proof              handoff.HandoffProof
	reclaimMode        string
	reclaimTargets     []reclaim.TargetApp
	reclaimSkipped     []reclaim.SkippedTarget
	wailsExe           string
	wailsSHA256        string
	authImages         map[string]string
	manifestPath       string
	heartbeat          func() supervisor.Heartbeat
	heartbeatServer    *prociso.LocalIPCServer
	probeOverlay       func() bool
	events             chan<- supervisor.PromptEvent
	spawn              func(string, []string, string) (*prociso.ManagedProcess, error)
	watchdog, brokerID journal.ProcessIdentity
	watchdogProcess    *prociso.ManagedProcess
	watchdogBound      <-chan error
	broker             *reclaim.BrokerClient
	stopMonitor        context.CancelFunc
	monitorDone        chan struct{}
	stopTickets        context.CancelFunc
	ticketsDone        chan struct{}
	requireIndependent bool
	cancelRun          context.CancelFunc
	ipcSrv             *prociso.LocalIPCServer
	ipcRecordPath      string
	handoffAckPipe     string
	handoffAckTicket   string
}

func (h *cliHostOps) closeIPC() {
	if h.watchdogProcess != nil {
		h.watchdogProcess.Close()
	}
	if h.heartbeatServer != nil {
		h.heartbeatServer.Close()
	}
	h.stopBrokerMonitor()
	if h.broker != nil {
		h.broker.Close()
	}
	if h.stopTickets != nil {
		h.stopTickets()
		<-h.ticketsDone
	}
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

func (h *cliHostOps) armSoftExit() error {
	tickets := journal.NewTicketStore(30 * time.Second)
	softExitTicket, err := tickets.Issue()
	if err != nil {
		return fmt.Errorf("issue Agent soft-exit ticket: %w", err)
	}
	pid := uint32(os.Getpid())
	ct, ok := journal.ProcessCreateTime100ns(pid)
	if !ok || ct <= 0 {
		return errors.New("missing supervisor creation time")
	}
	ep := "reims-soft-" + journal.GenerateSessionID()
	desktop := journal.ProcessIdentity{PID: h.proof.WailsPID, CreateTime100ns: h.proof.WailsCreateTime100ns}
	srv, err := prociso.NewLocalIPCServer(ep, tickets, func(peer prociso.PeerIdentity, req prociso.IPCRequest) prociso.IPCResponse {
		if !prociso.MatchesProcess(peer.PID, h.watchdog) && !prociso.MatchesProcess(peer.PID, desktop) {
			return prociso.IPCResponse{Error: prociso.ErrIPCUnauthorized.Error()}
		}
		if req.Method == "soft_exit" && h.cancelRun != nil {
			h.cancelRun()
			return prociso.IPCResponse{OK: true}
		}
		return prociso.IPCResponse{OK: false, Error: "unsupported method"}
	}, h.watchdog, desktop)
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
	// Renew the single-use handoff/soft-exit ticket independently of heartbeats.
	ctx, stop := context.WithCancel(context.Background())
	h.stopTickets = stop
	h.ticketsDone = make(chan struct{})
	go func() {
		defer close(h.ticketsDone)
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				token, err := tickets.Issue()
				if err != nil {
					continue
				}
				data, err := json.Marshal(agentIPCRecord{srv.Endpoint(), token, pid, ct})
				if err == nil {
					if err := atomicfile.Write(recPath, data, 0o600); err != nil {
						fmt.Fprintf(os.Stderr, "renew supervisor soft-exit ticket: %v\n", err)
					}
				}
			}
		}
	}()
	return nil
}

func (h *cliHostOps) DetachWailsAndWaitExit(ctx context.Context) error {
	// Check the original process handle. A reused PID or a process that
	// exited with Windows STILL_ACTIVE as its exit code cannot pass this gate.
	if err := h.awaitWatchdogBinding(ctx); err != nil {
		return err
	}
	if ep := strings.TrimSpace(h.handoffAckPipe); ep != "" && strings.TrimSpace(h.handoffAckTicket) != "" {
		ackCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		c, err := prociso.DialProcessIPC(ackCtx, ep, h.handoffAckTicket, journal.ProcessIdentity{PID: h.proof.WailsPID, CreateTime100ns: h.proof.WailsCreateTime100ns})
		if err == nil {
			if exited, waitErr := h.watchdogProcess.Wait(0); waitErr != nil || exited {
				err = errors.Join(errors.New("watchdog exited before overlay_ready"), waitErr)
			} else {
				err = c.CallContext(ackCtx, "overlay_ready", nil, nil)
			}
			_ = c.Close()
		}
		cancel()
		if err != nil {
			return fmt.Errorf("send handoff overlay_ready ACK: %w", err)
		}
	}
	err := waitIdentityExit(ctx, h.proof.WailsPID, h.proof.WailsCreateTime100ns, 10*time.Second, fmt.Sprintf("handing-off Wails pid=%d did not exit within 10s", h.proof.WailsPID))
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		if strings.HasPrefix(err.Error(), "handing-off Wails pid=") {
			return err
		}
		return fmt.Errorf("verify Wails pid=%d exit: %w", h.proof.WailsPID, err)
	}
	return nil
}

// waitIdentityExit blocks via OS kernel wait (WaitForMultipleObjects / pidfd)
// instead of polling OpenProcess, distinguishing inner timeout vs parent ctx.
func waitIdentityExit(ctx context.Context, pid uint32, createTime100ns int64, timeout time.Duration, timeoutMsg string) error {
	if pid == 0 {
		return nil
	}
	if createTime100ns <= 0 {
		return fmt.Errorf("invalid process create time %d for pid=%d", createTime100ns, pid)
	}
	waitCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		waitCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	err := prociso.WaitProcessExit(waitCtx, pid, uint64(createTime100ns))
	if err == nil {
		return nil
	}
	if timeout > 0 && errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil && timeoutMsg != "" {
		return errors.New(timeoutMsg)
	}
	return err
}

func (h *cliHostOps) ReclaimHost(ctx context.Context, j *journal.SessionJournal) error {
	mode := strings.ToLower(strings.TrimSpace(h.reclaimMode))
	if mode == "" || mode == "none" || len(h.reclaimTargets) == 0 {
		return nil
	}
	store := journal.NewStore(h.dataRoot)
	protected := map[uint32]bool{
		uint32(os.Getpid()): true,
	}
	if h.proof.WailsPID > 0 {
		protected[h.proof.WailsPID] = true
	}

	runTierB := func(targets []reclaim.TargetApp) error {
		if len(h.authImages) == 0 {
			return fmt.Errorf("%w: --authorized-manifest is required for Tier B reclaim", reclaim.ErrUnauthorizedRelaunch)
		}
		exec := &reclaim.TierBExecutor{AuthorizedImages: h.authImages}
		skipped, err := exec.CloseApps(ctx, store, j, targets, protected)
		h.reclaimSkipped = append(h.reclaimSkipped[:0], skipped...)
		return err
	}

	switch mode {
	case "tier-a", "auto":
		if h.broker == nil {
			if mode == "auto" {
				return runTierB(h.reclaimTargets)
			}
			return errors.New("tier-a requires an independent RM Broker")
		}
		if len(h.authImages) == 0 {
			return reclaim.ErrUnauthorizedRelaunch
		}
		protected[h.brokerID.PID], protected[h.watchdog.PID] = true, true
		call, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		exec := &reclaim.TierBExecutor{AuthorizedImages: h.authImages}
		skipped, err := exec.CloseWithBroker(call, store, j, h.reclaimTargets, protected, h.broker, mode == "auto")
		h.reclaimSkipped = skipped
		if call.Err() != nil {
			return errors.Join(err, supervisor.ErrBrokerLost, h.stopStalledBroker())
		}
		if err == nil && j.Reclaim.Tier == reclaim.TierARM {
			h.monitorBroker()
		}
		return err
	case "tier-b":
		return runTierB(h.reclaimTargets)
	default:
		return fmt.Errorf("unsupported --reclaim-mode %q (want none|auto|tier-a|tier-b)", h.reclaimMode)
	}
}

func (h *cliHostOps) SampleBudget(context.Context) budget.Result {
	return budget.Evaluate(budget.SampleHost(), h.guestRAMMiB, budget.DefaultPolicy(), time.Now())
}

func (h *cliHostOps) ApplyBestEffortTuning(_ context.Context, vmPID uint32, j *journal.SessionJournal) error {
	if vmPID > 0 {
		_ = budget.SetProcessMemoryPriorityNormal(vmPID)
	}
	if h.vmDir == "" {
		return nil
	}
	// Guest restarts share the original recovery record until it is restored.
	path := journal.NormalizePath(h.vmDir)
	for _, attr := range j.HostMutations.IndexAttrs {
		if attr.Phase != journal.WALRestored && journal.NormalizePath(attr.Path) == path {
			return nil
		}
	}
	vmRoot := filepath.Join(h.dataRoot, "vms")
	origHad, err := budget.ReadDirNotContentIndexed(vmRoot, h.vmDir)
	if err != nil || origHad {
		return nil
	}

	store := journal.NewStore(h.dataRoot)
	idx := len(j.HostMutations.IndexAttrs)
	j.HostMutations.IndexAttrs = append(j.HostMutations.IndexAttrs, journal.IndexAttrEntry{
		Path:          h.vmDir,
		HadNotIndexed: origHad,
		Phase:         journal.WALIntentPending,
	})
	if store.Save(j) != nil || j.TransitionIndexAttrPhase(idx, journal.WALMutating) != nil || store.Save(j) != nil {
		return nil
	}
	if _, err := budget.ApplyDirNotContentIndexed(vmRoot, h.vmDir); err == nil {
		if j.TransitionIndexAttrPhase(idx, journal.WALCommitted) == nil {
			_ = store.Save(j)
		}
	}
	return nil
}

func (h *cliHostOps) RestoreDesktopFirst(shellWasExplorer bool) error {
	return prociso.EnsureExplorerShellIfExpected(shellWasExplorer)
}

func (h *cliHostOps) RestoreReclaimedHost(ctx context.Context, j *journal.SessionJournal, bypass bool) error {
	h.stopBrokerMonitor()
	store := journal.NewStore(h.dataRoot)
	return h.restore(ctx, store, j, "agent", bypass)
}

func (h *cliHostOps) RelaunchWails(ctx context.Context) error {
	exe := strings.TrimSpace(h.wailsExe)
	if exe == "" {
		return nil
	}
	// Handoff may have been cancelled before the original shell exited.
	if h.proof.WailsPID != 0 {
		alive, err := journal.ProcessAliveCheck(h.proof.WailsPID, h.proof.WailsCreateTime100ns)
		if err != nil || alive {
			return err
		}
	}
	return reclaim.WailsLauncher{ExePath: exe, ExpectedSHA256: h.wailsSHA256}.RelaunchWails(ctx)
}

func cmdRun(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	runtimeKind := fs.String("runtime", "fyrun", "runtime adapter (fyrun|qemu)")
	dataRoot := fs.String("data-root", "", "Reims data root directory")
	handoffProofPath := fs.String("handoff-proof", "", "path to single-use Wails handoff admission proof (required)")
	handoffAckPipe := fs.String("handoff-ack-pipe", "", "optional shell handoff ACK IPC endpoint")
	handoffAckTicket := fs.String("handoff-ack-ticket", "", "optional 256-bit handoff ACK ticket")
	vmName := fs.String("vm-name", "", "VM name")
	vmDir := fs.String("vm-dir", "", "VM working directory")
	vmmExe := fs.String("vmm-exe", "", "path to fyrun or QEMU executable")
	vmmSHA256 := fs.String("vmm-sha256", "", "optional 64-hex SHA-256 of --vmm-exe (mandatory with --load-state)")
	configPath := fs.String("config", "", "path to fyrun.json (for fyrun runtime)")
	qmpNetwork := fs.String("qmp-network", "unix", "QMP transport network for qemu runtime (unix|tcp)")
	qmpAddr := fs.String("qmp-addr", "", "QMP socket/address (for qemu runtime)")
	qemuArgsJSON := fs.String("qemu-args-json", "", "path to JSON array of QEMU launch arguments (required for --runtime=qemu)")
	nativeFS := fs.Bool("native-fullscreen", true, "request borderless native fullscreen")
	exitHotkey := fs.String("exit-hotkey", "Ctrl+Shift+F12", "native exit menu hotkey")
	prefaultMiB := fs.Int("prefault-limit-mib", 0, "optional prefault limit in MiB")
	loadState := fs.String("load-state", "", "optional snapshot path to restore")
	saveState := fs.String("save-state-on-exit", "", "optional snapshot path to save on exit")
	reclaimMode := fs.String("reclaim-mode", "none", "host reclaim mode (none|auto|tier-a|tier-b)")
	reclaimTargetsPath := fs.String("reclaim-targets", "", "optional JSON file listing user-selected reclaim TargetApps")
	requireIndep := fs.Bool("require-independent", true, "fail preflight if agent is still inside an outer Windows Job")
	wailsExe := fs.String("wails-exe", "", "optional trusted Wails executable to relaunch")
	wailsSHA := fs.String("wails-sha256", "", "expected 64-hex SHA-256 of --wails-exe")
	manifestPath := fs.String("authorized-manifest", "", "optional trusted relaunch manifest")
	if err := fs.Parse(args); err != nil {
		return err
	}
	root := strings.TrimSpace(*dataRoot)
	if root == "" || strings.TrimSpace(*vmmExe) == "" {
		return errors.New("--data-root and --vmm-exe are required")
	}
	rtKind := strings.ToLower(strings.TrimSpace(*runtimeKind))
	if rtKind != "" && rtKind != "fyrun" && rtKind != "qemu" {
		return fmt.Errorf("unsupported --runtime %q (expected fyrun or qemu)", *runtimeKind)
	}

	proof, err := handoff.ConsumeHandoffProof(*handoffProofPath, root)
	if err != nil {
		return err
	}

	var authImages map[string]string
	if mp := strings.TrimSpace(*manifestPath); mp != "" {
		m, err := reclaim.LoadAuthorizedManifest(mp)
		if err != nil {
			return err
		}
		authImages = m.Images
	}
	var targets []reclaim.TargetApp
	if tp := strings.TrimSpace(*reclaimTargetsPath); tp != "" {
		raw, err := os.ReadFile(tp)
		if err != nil {
			return fmt.Errorf("read reclaim targets: %w", err)
		}
		if err := json.Unmarshal(raw, &targets); err != nil {
			return fmt.Errorf("parse reclaim targets: %w", err)
		}
	}

	job, err := prociso.NewRuntimeJob()
	if err != nil {
		return err
	}
	defer job.Close()

	runCtx, cancelRun := context.WithCancel(context.Background())
	defer cancelRun()

	events := make(chan supervisor.PromptEvent, 32)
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

	// Register kernel-level Win32 RegisterHotKey host exit channel alongside engine IPC!
	hostHKRegistered := false
	if hk, hkErr := overlay.StartHostExitHotkey(*exitHotkey, func(ch overlay.HotkeyChannel) {
		select {
		case events <- supervisor.PromptEvent{
			Kind:       "hotkey",
			SessionGen: wm.CardSessionGen(),
			Hotkey:     *exitHotkey,
			Channel:    ch,
		}:
		default:
		}
	}); hkErr == nil {
		hostHKRegistered = true
		defer hk.Close()
	}

	var rtAdapter supervisor.RuntimeAdapter
	var driverID string
	var guestRAM uint64 = 1024
	name := strings.TrimSpace(*vmName)
	dir := strings.TrimSpace(*vmDir)

	switch rtKind {
	case "qemu":
		if strings.TrimSpace(*qmpAddr) == "" {
			return errors.New("--qmp-addr is required for --runtime=qemu")
		}
		if strings.TrimSpace(*qemuArgsJSON) == "" {
			return errors.New("--qemu-args-json is required for --runtime=qemu")
		}
		rawQEMUArgs, err := os.ReadFile(*qemuArgsJSON)
		if err != nil {
			return fmt.Errorf("read --qemu-args-json: %w", err)
		}
		var qemuArgs []string
		if err := json.Unmarshal(rawQEMUArgs, &qemuArgs); err != nil {
			return fmt.Errorf("parse --qemu-args-json: %w", err)
		}
		if len(qemuArgs) == 0 {
			return qemuadapter.ErrEmptyQEMUArgs
		}
		if name == "" {
			name = "qemu-native-vm"
		}
		driverID = "reims.driver.qemu"
		qa := qemuadapter.New(qemuadapter.Config{
			QEMUPath:             *vmmExe,
			ExpectedBinarySHA256: *vmmSHA256,
			Args:                 qemuArgs,
			VMDir:                dir,
			QMPNetwork:           *qmpNetwork,
			QMPAddress:           *qmpAddr,
			RequireFullscreen:    *nativeFS,
			HasHostHotkeyChannel: hostHKRegistered,
			RuntimeJob:           job,
			PromptSink:           events,
		})
		defer qa.Close()
		rtAdapter = qa
	case "", "fyrun":
		if strings.TrimSpace(*configPath) == "" {
			return errors.New("--config is required for --runtime=fyrun")
		}
		rawCfg, err := os.ReadFile(*configPath)
		if err != nil {
			return fmt.Errorf("read VM config %s: %w", *configPath, err)
		}
		var vmCfg vmmproto.VMConfig
		if err := json.Unmarshal(rawCfg, &vmCfg); err != nil {
			return fmt.Errorf("parse VM config: %w", err)
		}
		if name != "" {
			vmCfg.Name = name
		}
		if vmCfg.Name == "" {
			vmCfg.Name = "native-vm"
		}
		name = vmCfg.Name
		if dir == "" {
			dir = filepath.Dir(*configPath)
		}
		if vmCfg.MemoryMiB > 0 {
			guestRAM = uint64(vmCfg.MemoryMiB)
		}
		driverID = vmmproto.DriverID
		va := vmmadapter.New(vmmadapter.Config{
			VMConfig:             vmCfg,
			VMDir:                dir,
			VMMPath:              *vmmExe,
			RuntimeJob:           job,
			HasHostHotkeyChannel: hostHKRegistered,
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
		defer va.Close()
		rtAdapter = va
	default:
		return fmt.Errorf("unsupported --runtime %q (expected fyrun or qemu)", *runtimeKind)
	}

	hostOps := &cliHostOps{
		dataRoot:           root,
		vmDir:              dir,
		guestRAMMiB:        guestRAM,
		proof:              proof,
		reclaimMode:        *reclaimMode,
		reclaimTargets:     targets,
		wailsExe:           *wailsExe,
		wailsSHA256:        *wailsSHA,
		authImages:         authImages,
		manifestPath:       *manifestPath,
		events:             events,
		probeOverlay:       overlayResponsive,
		requireIndependent: *requireIndep,
		cancelRun:          cancelRun,
		handoffAckPipe:     *handoffAckPipe,
		handoffAckTicket:   *handoffAckTicket,
	}
	defer hostOps.closeIPC()

	sup := supervisor.New(supervisor.Config{
		VMName:           name,
		DriverID:         driverID,
		ShellWasExplorer: prociso.HasExplorerShell(),
		Store:            journal.NewStore(root),
		Runtime:          rtAdapter,
		Host:             hostOps,
		Overlay:          wm,
		Events:           events,
	})
	hostOps.heartbeat = sup.Heartbeat
	runErr := sup.Run(runCtx)
	_ = writeJSON(out, map[string]any{
		"vm_name":            name,
		"runtime":            *runtimeKind,
		"host_hotkey_active": hostHKRegistered,
		"final_state":        sup.State(),
		"history":            sup.History(),
		"ok":                 runErr == nil,
	})
	return runErr
}
