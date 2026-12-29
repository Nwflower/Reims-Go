package vmmadapter

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/linux/vmmdriver"
	"github.com/Nwflower/reims-go/internal/nativemode/firstframe"
	"github.com/Nwflower/reims-go/internal/nativemode/overlay"
	"github.com/Nwflower/reims-go/internal/nativemode/prociso"
	"github.com/Nwflower/reims-go/internal/nativemode/supervisor"
)

const (
	defaultReadyTimeout         = 15 * time.Second
	defaultFirstFrameTimeout    = 20 * time.Second
	defaultACPIShutdownTimeout  = 15 * time.Second
	defaultForceShutdownTimeout = 5 * time.Second
)

var (
	// ErrSuspendUnsupported indicates persistent suspend and background Park
	// remain disabled until full snapshot fingerprint/commit and independent
	// background supervision transfer are implemented (P0-1, P1-4).
	ErrSuspendUnsupported = errors.New("suspend and background park are disabled in this native-mode build")
	// ErrNoExitHotkeyChannel indicates neither the engine (input.hotkey) nor
	// the host registered a guaranteed escape hotkey channel (P1-6).
	ErrNoExitHotkeyChannel = errors.New("refusing fullscreen native mode without any verified exit-hotkey channel")
)

// HostWindowProbe reports host-verified visibility and fullscreen geometry for
// the exact same non-minimized HWND belonging to pid.
type HostWindowProbe func(pid uint32) (hwnd uint64, visible bool, fullscreen bool)

// OSProcessAliveFunc checks whether (pid, createTime100ns) is still alive at
// the OS level; errors MUST fail closed.
type OSProcessAliveFunc func(pid uint32, createTime100ns int64) (bool, error)

// Config configures a concrete reims-vmm RuntimeAdapter for supervisor.Supervisor.
type Config struct {
	VMConfig             vmmdriver.VMConfig
	VMDir                string
	VMMPath              string
	Launcher             vmmdriver.Launcher
	RuntimeJob           *prociso.RuntimeJob
	BinaryCaps           *BinaryCapabilities
	NativeOpts           NativeLaunchOptions
	HasHostHotkeyChannel bool
	ReadyTimeout         time.Duration
	FirstFrameTimeout    time.Duration
	ACPIShutdownTimeout  time.Duration
	ForceShutdownTimeout time.Duration
	StderrSink           io.Writer
	PromptSink           chan<- supervisor.PromptEvent
	ProbeHostWindow      HostWindowProbe
	VerifyOSProcessAlive OSProcessAliveFunc
}

type runtimeJobLauncher struct {
	onSpawned func(uint32, int64) error
	job       *prociso.RuntimeJob
	workDir   string
}

func (l runtimeJobLauncher) Launch(ctx context.Context, exe string, args []string) (vmmdriver.Process, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return prociso.SpawnInRuntimeJobWithStdio(l.job, exe, args, l.workDir, l.onSpawned)
}

// singleWaitProcess guarantees the underlying Process.Wait() is invoked at most
// once across monitorExit and error recovery paths (P1-1).
type singleWaitProcess struct {
	vmmdriver.Process
	once sync.Once
	code int
	err  error
}

func (p *singleWaitProcess) Wait() (int, error) {
	p.once.Do(func() {
		p.code, p.err = p.Process.Wait()
	})
	return p.code, p.err
}

type activeSession struct {
	*supervisor.RuntimeSession
	proc        *singleWaitProcess
	client      *vmmdriver.ControlClient
	stopForward func()
}

// Adapter implements supervisor.RuntimeAdapter backed by vmmdriver.ControlClient,
// suspended-create RuntimeJob isolation, D3 capability-probed CLI construction,
// FirstFrameGate, and fail-closed OS exit confirmation.
type Adapter struct {
	*supervisor.RuntimeAdapterBase
	cfg   Config
	probe helpProbe

	// opMu serializes launch replacement against shutdown/force-stop (P1-3).
	opMu sync.Mutex

	mu        sync.Mutex
	gen       vmmdriver.SessionGenCounter
	current   *activeSession
	lastArgs  []string
	lastCaps  BinaryCapabilities
	lastHello []string
	closedCh  chan struct{}
	closeOnce sync.Once
}

var _ supervisor.RuntimeAdapter = (*Adapter)(nil)

// New constructs a vmmadapter.Adapter ready to supervise reims-vmm sessions.
func New(cfg Config) *Adapter {
	base := supervisor.NewRuntimeAdapterBase(
		cfg.ReadyTimeout, cfg.FirstFrameTimeout, cfg.ACPIShutdownTimeout, cfg.ForceShutdownTimeout,
		defaultReadyTimeout, defaultFirstFrameTimeout, defaultACPIShutdownTimeout, defaultForceShutdownTimeout,
		supervisor.OSProcessAliveFunc(cfg.VerifyOSProcessAlive),
	)
	cfg.ReadyTimeout = base.ReadyTimeout
	cfg.FirstFrameTimeout = base.FirstFrameTimeout
	cfg.ACPIShutdownTimeout = base.ACPIShutdownTimeout
	cfg.ForceShutdownTimeout = base.ForceShutdownTimeout
	if cfg.ProbeHostWindow == nil {
		cfg.ProbeHostWindow = vmmdriver.DefaultHostWindowStateProbe
	}
	return &Adapter{
		RuntimeAdapterBase: base,
		cfg:                cfg,
		probe:              readBootHelp,
		closedCh:           make(chan struct{}),
	}
}

// LastLaunchArgs returns a copy of the CLI arguments used in the latest launch.
func (a *Adapter) LastLaunchArgs() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.lastArgs...)
}

// LastProbedCaps returns the BinaryCapabilities used for the latest launch.
func (a *Adapter) LastProbedCaps() BinaryCapabilities {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastCaps
}

// LastHelloCapabilities returns the engine capabilities returned by `hello`.
func (a *Adapter) LastHelloCapabilities() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.lastHello...)
}

// Close stops active event forwarders and unblocks any pending event delivery.
func (a *Adapter) Close() {
	a.closeOnce.Do(func() {
		close(a.closedCh)
	})
	a.mu.Lock()
	cur := a.current
	a.mu.Unlock()
	if cur != nil && cur.stopForward != nil {
		cur.stopForward()
	}
}

func (a *Adapter) resolveCaps(ctx context.Context) (BinaryCapabilities, error) {
	opts := a.cfg.NativeOpts
	if opts.ExpectedBinarySHA256 != "" {
		// Pin the exact path used for both probe and spawn, including when
		// a caller supplies cached capabilities or a custom launcher.
		if strings.TrimSpace(a.cfg.VMMPath) == "" {
			return BinaryCapabilities{}, ErrArtifactFingerprintMismatch
		}
		path, err := filepath.Abs(strings.TrimSpace(a.cfg.VMMPath))
		if err != nil {
			return BinaryCapabilities{}, err
		}
		a.cfg.VMMPath = path
		return probeBinary(ctx, path, opts.ExpectedBinarySHA256, a.cfg.BinaryCaps, a.probe)
	}
	if a.cfg.BinaryCaps != nil {
		return *a.cfg.BinaryCaps, nil
	}
	if opts.LoadStatePath != "" {
		return BinaryCapabilities{}, ErrArtifactFingerprintMismatch
	}
	if a.cfg.Launcher != nil && a.cfg.VMMPath == "" {
		return BinaryCapabilities{}, nil
	}
	caps, err := probeBinary(ctx, a.cfg.VMMPath, "", nil, a.probe)
	if err != nil {
		// Older binaries without `boot --help` degrade cleanly to empty caps.
		return BinaryCapabilities{}, nil
	}
	return caps, nil
}

func (a *Adapter) emitPromptReliable(ev supervisor.PromptEvent) {
	supervisor.EmitPromptReliable(a.cfg.PromptSink, a.closedCh, ev)
}

func (a *Adapter) emitPromptBestEffort(ev supervisor.PromptEvent) {
	if a.cfg.PromptSink == nil {
		return
	}
	select {
	case a.cfg.PromptSink <- ev:
	default:
	}
}

// Launch probes runtime capabilities, builds D3-downgradable args,
// spawns reims-vmm inside RuntimeJob (CREATE_SUSPENDED on Windows / dedicated
// PGID on Unix), records OS process identity before waiting for ready, and
// completes the Control Plane v1 ready + hello handshake.
func (a *Adapter) Launch(ctx context.Context, req supervisor.LaunchRequest) (supervisor.RuntimeLaunchInfo, error) {
	a.opMu.Lock()
	defer a.opMu.Unlock()

	caps, err := a.resolveCaps(ctx)
	if err != nil {
		return supervisor.RuntimeLaunchInfo{}, err
	}
	serialPath := filepath.Join(a.cfg.VMDir, "serial.log")
	args, err := BuildNativeBootArgs(a.cfg.VMConfig, serialPath, a.cfg.NativeOpts, caps)
	if err != nil {
		return supervisor.RuntimeLaunchInfo{}, err
	}

	launcher := a.cfg.Launcher
	if launcher == nil {
		if a.cfg.RuntimeJob != nil {
			launcher = runtimeJobLauncher{job: a.cfg.RuntimeJob, workDir: a.cfg.VMDir, onSpawned: req.OnSpawned}
			req.OnSpawned = nil // runtime job publishes before ResumeThread
		} else {
			launcher = vmmdriver.DefaultLauncher()
		}
	}
	exe := a.cfg.VMMPath
	if exe == "" {
		exe = "reims-vmm.exe"
	}

	rawProc, err := launcher.Launch(ctx, exe, args)
	if err != nil {
		return supervisor.RuntimeLaunchInfo{}, fmt.Errorf("launch reims-vmm: %w", err)
	}
	proc := &singleWaitProcess{Process: rawProc}

	pid, ct := supervisor.ResolveSpawnedIdentity(proc.PID(), rawProc)
	if err := req.PublishSpawn(proc, pid, ct); err != nil {
		return supervisor.RuntimeLaunchInfo{}, err
	}

	a.mu.Lock()
	if prev := a.current; prev != nil && prev.stopForward != nil {
		prev.stopForward()
	}
	gen := a.gen.Next()
	sess := &activeSession{
		RuntimeSession: supervisor.NewRuntimeSession(gen, pid, ct),
		proc:           proc,
	}
	a.current = sess
	a.lastArgs = append([]string(nil), args...)
	a.lastCaps = caps
	a.lastHello = nil
	a.mu.Unlock()
	a.SetCurrentSession(sess.RuntimeSession)

	launchInfo := supervisor.RuntimeLaunchInfo{
		ProcessSpawned:  true,
		SessionGen:      gen,
		VMMPID:          pid,
		CreateTime100ns: ct,
	}

	readyCtx, cancelReady := context.WithTimeout(ctx, a.cfg.ReadyTimeout)
	defer cancelReady()

	client, _, err := vmmdriver.StartControlClient(readyCtx, proc, func(st vmmdriver.ExitStatus) {
		sess.MarkExited(st.Code, st.Err)
		a.emitPromptReliable(supervisor.PromptEvent{
			Kind:       "vmm_exited",
			SessionGen: gen,
			ExitCode:   st.Code,
		})
	}, a.cfg.StderrSink)
	if err != nil {
		// singleWaitProcess guarantees underlying proc.Wait() runs at most once
		// even if monitorExit also awaited it (P1-1).
		go func() {
			code, wErr := proc.Wait()
			st := vmmdriver.ClassifyExitCode(code, wErr)
			sess.MarkExited(st.Code, st.Err)
		}()
		return launchInfo, err
	}

	helloCtx, cancelHello := context.WithTimeout(ctx, 2*time.Second)
	_, helloErr := client.Hello(helloCtx)
	cancelHello()
	var helloCaps []string
	if helloErr == nil {
		helloCaps = client.Capabilities()
	}

	a.mu.Lock()
	sess.client = client
	a.lastHello = append([]string(nil), helloCaps...)
	a.mu.Unlock()

	if a.cfg.NativeOpts.LoadStatePath != "" && (helloErr != nil || !client.HasCapability("vm.load_state")) {
		return launchInfo, fmt.Errorf("%w: engine hello failed or omitted vm.load_state (err=%v)", ErrUnsupportedLoadState, helloErr)
	}

	// P1-6: Fullscreen native mode MUST prove at least one verified escape
	// hotkey channel (engine input.hotkey OR host hotkey) before proceeding.
	hasEngineHotkey := helloErr == nil && client.HasCapability("input.hotkey")
	if a.cfg.NativeOpts.NativeFullscreen && !hasEngineHotkey && !a.cfg.HasHostHotkeyChannel {
		return launchInfo, ErrNoExitHotkeyChannel
	}

	rawEvents, unsub := client.SubscribeEvents()
	forwardStop := make(chan struct{})
	var stopOnce sync.Once
	sess.stopForward = func() {
		stopOnce.Do(func() {
			close(forwardStop)
			unsub()
		})
	}
	go a.forwardControlEvents(gen, sess, rawEvents, forwardStop)

	// A successful resume consumes the snapshot. ExitCodeReboot must cold boot.
	a.cfg.NativeOpts.LoadStatePath = ""
	launchInfo.SuspendOption = buildSuspendOption()
	return launchInfo, nil
}

// buildSuspendOption honestly disables both Persistent Suspend and Park until
// full snapshot commit/fingerprint and independent background supervision
// transfer are implemented (P0-1, P1-4).
func buildSuspendOption() overlay.SuspendOption {
	return overlay.SuspendOption{
		PersistentSupported: false,
		ParkSupported:       false,
		DisabledReason:      "当前版本尚未启用跨进程持久挂起或独立后台暂停监督，请使用安全关机退出",
	}
}

func (a *Adapter) forwardControlEvents(gen uint64, sess *activeSession, events <-chan vmmdriver.ControlEvent, stop <-chan struct{}) {
	for {
		select {
		case <-stop:
			return
		case ev, ok := <-events:
			if !ok {
				if !sess.IsExited() {
					a.emitPromptReliable(supervisor.PromptEvent{
						Kind:       "control_disconnected",
						SessionGen: gen,
					})
				}
				return
			}
			// Match frozen v1.5 / reims-vmm boot_window.rs action name strictly (P1-6).
			if ev.Event == "input.hotkey" && ev.Action == "native_exit_menu" {
				a.emitPromptBestEffort(supervisor.PromptEvent{
					Kind:       "hotkey",
					SessionGen: gen,
					Hotkey:     ev.Hotkey,
					Channel:    overlay.ChannelEngineIPC,
				})
			}
		}
	}
}

func (a *Adapter) sessionForGen(sessionGen uint64) (*activeSession, error) {
	if sessionGen == 0 {
		return nil, driver.ErrSessionGenerationMismatch
	}
	a.mu.Lock()
	cur := a.current
	a.mu.Unlock()
	if cur == nil || cur.Gen != sessionGen {
		return nil, driver.ErrSessionGenerationMismatch
	}
	return cur, nil
}

// AbortUnready kills an unready VMM process that failed before WaitFirstFrame.
func (a *Adapter) AbortUnready(_ context.Context) error {
	a.mu.Lock()
	cur := a.current
	a.mu.Unlock()
	if cur == nil {
		return nil
	}
	if cur.client != nil {
		return cur.client.Kill()
	}
	if cur.proc != nil {
		return cur.proc.Kill()
	}
	return nil
}

// WaitFirstFrame enforces the frozen v1.5 FirstFrameGate keyed by window_gen
// on v1.5 engines and explicit heuristic fallback on older runtimes.
func (a *Adapter) WaitFirstFrame(ctx context.Context, sessionGen uint64) (firstframe.Result, error) {
	sess, err := a.sessionForGen(sessionGen)
	if err != nil {
		return firstframe.Result{}, err
	}
	return vmmdriver.WaitClientFirstFrame(
		ctx,
		sess.client,
		sess.PID,
		a.cfg.NativeOpts.NativeFullscreen,
		a.cfg.FirstFrameTimeout,
		func() bool {
			_, gErr := a.sessionForGen(sessionGen)
			return gErr == nil && !sess.IsExited()
		},
		vmmdriver.HostWindowStateProbe(a.cfg.ProbeHostWindow),
	)
}

func mapGracefulOutcome(o vmmdriver.GracefulOutcome) supervisor.GracefulOutcome {
	switch o {
	case vmmdriver.GracefulNotSent:
		return supervisor.GracefulNotSent
	case vmmdriver.GracefulSentAck:
		return supervisor.GracefulSentAck
	default:
		return supervisor.GracefulIndeterminate
	}
}

// RequestGracefulShutdown sends at most one ACPI shutdown RPC for sessionGen
// and maps its exact 3-state delivery outcome to Supervisor.
func (a *Adapter) RequestGracefulShutdown(ctx context.Context, sessionGen uint64) (supervisor.GracefulOutcome, error) {
	a.opMu.Lock()
	defer a.opMu.Unlock()
	sess, err := a.sessionForGen(sessionGen)
	if err != nil {
		return supervisor.GracefulNotSent, err
	}
	if sess.client == nil {
		return supervisor.GracefulNotSent, errors.New("reims-vmm control client not initialized")
	}
	out, err := sess.client.RequestGracefulShutdown(ctx, a.cfg.ACPIShutdownTimeout)
	return mapGracefulOutcome(out), err
}

// ForceStop forcibly stops the VMM ONLY when sessionGen strictly matches the
// active session generation while serialized against session replacement (P1-3).
func (a *Adapter) ForceStop(ctx context.Context, sessionGen uint64) error {
	a.opMu.Lock()
	defer a.opMu.Unlock()
	sess, err := a.sessionForGen(sessionGen)
	if err != nil {
		return err
	}
	if sess.client == nil {
		if sess.proc != nil {
			return sess.proc.Kill()
		}
		return nil
	}
	return sess.client.ShutdownForce(ctx, a.cfg.ForceShutdownTimeout)
}

// Suspend fails closed until full persistent snapshot verification and
// independent background Park supervision are implemented (P0-1, P1-4).
func (a *Adapter) Suspend(_ context.Context, sessionGen uint64, _ bool) error {
	if _, err := a.sessionForGen(sessionGen); err != nil {
		return err
	}
	return ErrSuspendUnsupported
}
