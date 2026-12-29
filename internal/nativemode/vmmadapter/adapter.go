package vmmadapter

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/linux/vmmdriver"
	"github.com/Nwflower/reims-go/internal/nativemode/firstframe"
	"github.com/Nwflower/reims-go/internal/nativemode/journal"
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
	job     *prociso.RuntimeJob
	workDir string
}

func (l runtimeJobLauncher) Launch(ctx context.Context, exe string, args []string) (vmmdriver.Process, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return prociso.SpawnInRuntimeJobWithStdio(l.job, exe, args, l.workDir)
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

type createTimeProvider interface {
	CreateTime100ns() int64
}

type activeSession struct {
	gen             uint64
	proc            *singleWaitProcess
	client          *vmmdriver.ControlClient
	pid             uint32
	createTime100ns int64
	exitDone        chan struct{}
	exitOnce        sync.Once
	exitMu          sync.Mutex
	exited          bool
	exitStatus      vmmdriver.ExitStatus
	stopForward     func()
}

func (s *activeSession) markExited(st vmmdriver.ExitStatus) {
	s.exitOnce.Do(func() {
		s.exitMu.Lock()
		s.exited = true
		s.exitStatus = st
		s.exitMu.Unlock()
		close(s.exitDone)
	})
}

func (s *activeSession) isExited() bool {
	s.exitMu.Lock()
	defer s.exitMu.Unlock()
	return s.exited
}

func (s *activeSession) status() (vmmdriver.ExitStatus, bool) {
	s.exitMu.Lock()
	defer s.exitMu.Unlock()
	return s.exitStatus, s.exited
}

// Adapter implements supervisor.RuntimeAdapter backed by vmmdriver.ControlClient,
// suspended-create RuntimeJob isolation, D3 capability-probed CLI construction,
// FirstFrameGate, and fail-closed OS exit confirmation.
type Adapter struct {
	cfg Config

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
	if cfg.ReadyTimeout <= 0 {
		cfg.ReadyTimeout = defaultReadyTimeout
	}
	if cfg.FirstFrameTimeout <= 0 {
		cfg.FirstFrameTimeout = defaultFirstFrameTimeout
	}
	if cfg.ACPIShutdownTimeout <= 0 {
		cfg.ACPIShutdownTimeout = defaultACPIShutdownTimeout
	}
	if cfg.ForceShutdownTimeout <= 0 {
		cfg.ForceShutdownTimeout = defaultForceShutdownTimeout
	}
	if cfg.ProbeHostWindow == nil {
		cfg.ProbeHostWindow = vmmdriver.DefaultHostWindowStateProbe
	}
	if cfg.VerifyOSProcessAlive == nil {
		cfg.VerifyOSProcessAlive = journal.ProcessAliveCheck
	}
	return &Adapter{
		cfg:      cfg,
		closedCh: make(chan struct{}),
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
	if a.cfg.BinaryCaps != nil {
		return *a.cfg.BinaryCaps, nil
	}
	if a.cfg.Launcher != nil && a.cfg.VMMPath == "" {
		return BinaryCapabilities{}, nil
	}
	caps, err := ProbeBinaryCapabilities(ctx, a.cfg.VMMPath)
	if err != nil {
		// If resuming --load-state or verifying an explicit SHA-256, probe failure
		// MUST fail closed immediately (P1-5).
		if a.cfg.NativeOpts.LoadStatePath != "" || a.cfg.NativeOpts.ExpectedBinarySHA256 != "" {
			return BinaryCapabilities{}, err
		}
		// Older binaries without `boot --help` degrade cleanly to empty caps.
		return BinaryCapabilities{}, nil
	}
	return caps, nil
}

// emitPromptReliable delivers critical lifecycle events (vmm_exited,
// control_disconnected) without dropping them if PromptSink is momentarily full
// (P1-8), unblocking only when Adapter.Close() is called.
func (a *Adapter) emitPromptReliable(ev supervisor.PromptEvent) {
	if a.cfg.PromptSink == nil {
		return
	}
	go func() {
		select {
		case a.cfg.PromptSink <- ev:
		case <-a.closedCh:
		}
	}()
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

// LaunchAndWaitReady probes runtime capabilities, builds D3-downgradable args,
// spawns reims-vmm inside RuntimeJob (CREATE_SUSPENDED on Windows / dedicated
// PGID on Unix), records OS process identity before waiting for ready, and
// completes the Control Plane v1 ready + hello handshake.
func (a *Adapter) LaunchAndWaitReady(ctx context.Context) (supervisor.RuntimeLaunchInfo, error) {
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
			launcher = runtimeJobLauncher{job: a.cfg.RuntimeJob, workDir: a.cfg.VMDir}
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

	pid := uint32(0)
	if rawPID := proc.PID(); rawPID > 0 {
		pid = uint32(rawPID)
	}
	var ct int64
	if prov, ok := rawProc.(createTimeProvider); ok {
		ct = prov.CreateTime100ns()
	}
	if ct == 0 && pid > 0 {
		if t, ok := journal.ProcessCreateTime100ns(pid); ok {
			ct = t
		}
	}

	a.mu.Lock()
	if prev := a.current; prev != nil && prev.stopForward != nil {
		prev.stopForward()
	}
	gen := a.gen.Next()
	sess := &activeSession{
		gen:             gen,
		proc:            proc,
		pid:             pid,
		createTime100ns: ct,
		exitDone:        make(chan struct{}),
	}
	a.current = sess
	a.lastArgs = append([]string(nil), args...)
	a.lastCaps = caps
	a.lastHello = nil
	a.mu.Unlock()

	launchInfo := supervisor.RuntimeLaunchInfo{
		ProcessSpawned:  true,
		SessionGen:      gen,
		VMMPID:          pid,
		CreateTime100ns: ct,
	}

	readyCtx, cancelReady := context.WithTimeout(ctx, a.cfg.ReadyTimeout)
	defer cancelReady()

	client, _, err := vmmdriver.StartControlClient(readyCtx, proc, func(st vmmdriver.ExitStatus) {
		sess.markExited(st)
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
			sess.markExited(vmmdriver.ClassifyExitCode(code, wErr))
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
				if !sess.isExited() {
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
	if cur == nil || cur.gen != sessionGen {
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
		sess.pid,
		a.cfg.NativeOpts.NativeFullscreen,
		a.cfg.FirstFrameTimeout,
		func() bool {
			_, gErr := a.sessionForGen(sessionGen)
			return gErr == nil && !sess.isExited()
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

// WaitGracefulExit waits for an already-sent ACPI shutdown to terminate the
// process without ever re-injecting a second ACPI request.
func (a *Adapter) WaitGracefulExit(ctx context.Context, sessionGen uint64) (supervisor.RuntimeExitEvent, error) {
	sess, err := a.sessionForGen(sessionGen)
	if err != nil {
		return supervisor.RuntimeExitEvent{}, err
	}
	timer := time.NewTimer(a.cfg.ACPIShutdownTimeout)
	defer timer.Stop()
	select {
	case <-sess.exitDone:
		st, _ := sess.status()
		return supervisor.RuntimeExitEvent{SessionGen: sessionGen, ExitCode: st.Code, Err: st.Err}, nil
	case <-ctx.Done():
		return supervisor.RuntimeExitEvent{}, ctx.Err()
	case <-timer.C:
		return supervisor.RuntimeExitEvent{}, driver.ErrGracefulShutdownTimeout
	}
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

// WaitExit waits for the VMM process to terminate AND verifies via OS process
// identity check that the process is truly dead (fail-closed).
func (a *Adapter) WaitExit(ctx context.Context, sessionGen uint64) (supervisor.RuntimeExitEvent, error) {
	sess, err := a.sessionForGen(sessionGen)
	if err != nil {
		return supervisor.RuntimeExitEvent{}, err
	}
	select {
	case <-sess.exitDone:
	case <-ctx.Done():
		return supervisor.RuntimeExitEvent{}, ctx.Err()
	}
	stopped, vErr := a.VerifyStopped(ctx, sessionGen)
	if vErr != nil {
		return supervisor.RuntimeExitEvent{}, fmt.Errorf("verify VMM OS exit: %w", vErr)
	}
	if !stopped {
		return supervisor.RuntimeExitEvent{}, supervisor.ErrVMMExitUnconfirmed
	}
	st, _ := sess.status()
	return supervisor.RuntimeExitEvent{SessionGen: sessionGen, ExitCode: st.Code, Err: st.Err}, nil
}

// VerifyStopped confirms BOTH that the supervised client exited AND that the
// OS no longer reports (pid, createTime100ns) alive. Unknown PID (0) or any OS
// query error fails closed (P1-2).
func (a *Adapter) VerifyStopped(_ context.Context, sessionGen uint64) (bool, error) {
	sess, err := a.sessionForGen(sessionGen)
	if err != nil {
		return false, err
	}
	if !sess.isExited() {
		return false, nil
	}
	if sess.pid == 0 {
		return false, fmt.Errorf("%w: VMM PID is unknown (0)", supervisor.ErrVMMExitUnconfirmed)
	}
	alive, err := a.cfg.VerifyOSProcessAlive(sess.pid, sess.createTime100ns)
	if err != nil {
		return false, err
	}
	return !alive, nil
}

// FocusGuest verifies session generation and process creation time before
// focusing the VMM display window.
func (a *Adapter) FocusGuest(_ context.Context, sessionGen uint64) error {
	sess, err := a.sessionForGen(sessionGen)
	if err != nil {
		return err
	}
	if sess.pid == 0 || sess.createTime100ns == 0 {
		return host.ErrDisplayWindowNotFound
	}
	if curCT, ok := host.ProcessCreateTime(sess.pid); !ok || curCT != sess.createTime100ns {
		return fmt.Errorf("VMM pid %d identity mismatch", sess.pid)
	}
	if !host.FocusProcessTreeWindow([]uint32{sess.pid}) {
		return host.ErrDisplayWindowNotFound
	}
	return nil
}
