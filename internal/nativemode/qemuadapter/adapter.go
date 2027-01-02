// Package qemuadapter implements supervisor.RuntimeAdapter for QEMU guests
// controlled over QMP (supporting both macOS and Linux QEMU-KVM native mode
// alongside vmmadapter per docs/specs/native-mode-windows-v1.md §8).
package qemuadapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Nwflower/reims-go/internal/contracts/driver"
	"github.com/Nwflower/reims-go/internal/linux/vmmproto"
	"github.com/Nwflower/reims-go/internal/nativemode/firstframe"
	"github.com/Nwflower/reims-go/internal/nativemode/overlay"
	"github.com/Nwflower/reims-go/internal/nativemode/prociso"
	"github.com/Nwflower/reims-go/internal/nativemode/reclaim"
	"github.com/Nwflower/reims-go/internal/nativemode/supervisor"
	"github.com/Nwflower/reims-go/internal/qmp"
)

const (
	defaultReadyTimeout         = 20 * time.Second
	defaultFirstFrameTimeout    = 30 * time.Second
	defaultACPIShutdownTimeout  = 20 * time.Second
	defaultForceShutdownTimeout = 5 * time.Second
)

var (
	// ErrQEMUBinaryFingerprintMismatch indicates QEMU binary SHA-256 verification
	// failed before launch or suspend resume (v1.5 §8).
	ErrQEMUBinaryFingerprintMismatch = errors.New("QEMU binary SHA-256 fingerprint verification failed")
	// ErrNoExitHotkeyChannel indicates fullscreen QEMU native mode lacks a host hotkey channel.
	ErrNoExitHotkeyChannel = errors.New("QEMU native fullscreen requires a registered host exit-hotkey channel")
	// ErrEmptyQEMUArgs indicates QEMU launch arguments were missing (P0-2).
	ErrEmptyQEMUArgs = errors.New("QEMU launch requires non-empty VM arguments")
	// ErrQMPEndpointAlreadyInUse indicates another process is already listening
	// on the configured QMP address before launch, preventing session hijacking (P0-2).
	ErrQMPEndpointAlreadyInUse = errors.New("QMP endpoint is already accepting connections before QEMU launch")
)

func qmpSpecMatches(spec, netKind, addr string) bool {
	prefix := fmt.Sprintf("%s:%s", netKind, addr)
	if !strings.HasPrefix(spec, prefix) {
		return false
	}
	rest := spec[len(prefix):]
	return rest == "" || strings.HasPrefix(rest, ",")
}

// BuildLaunchArgs validates non-empty base QEMU args, QMP network/address, and
// ensures a single exact -qmp server endpoint argument is bound for this child.
func BuildLaunchArgs(baseArgs []string, qmpNet, qmpAddr string) ([]string, error) {
	if len(baseArgs) == 0 {
		return nil, ErrEmptyQEMUArgs
	}
	netKind := strings.ToLower(strings.TrimSpace(qmpNet))
	if netKind == "" {
		netKind = "unix"
	}
	if netKind != "unix" && netKind != "tcp" {
		return nil, fmt.Errorf("unsupported QMP network %q (want unix or tcp)", qmpNet)
	}
	addr := strings.TrimSpace(qmpAddr)
	if addr == "" {
		return nil, errors.New("QMP address is required")
	}
	args := append([]string(nil), baseArgs...)
	qmpCount := 0
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "-qmp":
			if i+1 >= len(args) {
				return nil, errors.New("dangling -qmp flag without endpoint value")
			}
			if !qmpSpecMatches(args[i+1], netKind, addr) {
				return nil, fmt.Errorf("explicit -qmp argument %q does not strictly match %s:%s", args[i+1], netKind, addr)
			}
			qmpCount++
			i++
		case strings.HasPrefix(args[i], "-qmp="):
			spec := strings.TrimPrefix(args[i], "-qmp=")
			if !qmpSpecMatches(spec, netKind, addr) {
				return nil, fmt.Errorf("explicit %q does not strictly match %s:%s", args[i], netKind, addr)
			}
			qmpCount++
		}
	}
	if qmpCount > 1 {
		return nil, fmt.Errorf("conflicting duplicate -qmp arguments (%d)", qmpCount)
	}
	if qmpCount == 0 {
		args = append(args, "-qmp", fmt.Sprintf("%s:%s,server=on,wait=off", netKind, addr))
	}
	return args, nil
}

// Process abstracts a supervised QEMU child process.
type Process interface {
	PID() int
	Wait() (int, error)
	Kill() error
}

// Launcher spawns a QEMU child process.
type Launcher interface {
	Launch(ctx context.Context, exe string, args []string, workDir string) (Process, error)
}

type jobLauncher struct {
	onSpawned func(uint32, int64) error
	job       *prociso.RuntimeJob
}

func (l jobLauncher) Launch(ctx context.Context, exe string, args []string, workDir string) (Process, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	child, err := prociso.SpawnInRuntimeJobNullIO(l.job, exe, args, workDir, l.onSpawned)
	if err != nil {
		return nil, err
	}
	return child, nil
}

// Config configures one QEMU native-mode RuntimeAdapter.
type Config struct {
	QEMUPath             string
	ExpectedBinarySHA256 string
	Args                 []string
	VMDir                string
	QMPNetwork           string // "unix" or "tcp"
	QMPAddress           string
	RequireFullscreen    bool
	HasHostHotkeyChannel bool
	SuspendSupported     bool
	VMStatePath          string
	SealSnapshot         func([]string) error
	VerifyQMPPeer        func(net.Conn) error
	Launcher             Launcher
	RuntimeJob           *prociso.RuntimeJob
	ReadyTimeout         time.Duration
	FirstFrameTimeout    time.Duration
	ACPIShutdownTimeout  time.Duration
	ForceShutdownTimeout time.Duration
	PromptSink           chan<- supervisor.PromptEvent
	ProbeHostWindow      vmmproto.HostWindowStateProbe
	VerifyOSProcessAlive func(pid uint32, createTime100ns int64) (bool, error)
}

type qemuSession struct {
	*supervisor.RuntimeSession
	proc        Process
	acpiClaimed atomic.Bool
	qmpMu       sync.Mutex // serialize individual commands on QEMU's single-client endpoint
	qmpConn     *qmp.Conn
}

func (s *qemuSession) closeQMPLocked() {
	if s.qmpConn != nil {
		_ = s.qmpConn.Close()
		s.qmpConn = nil
	}
}

func (s *qemuSession) closeQMP() {
	s.qmpMu.Lock()
	defer s.qmpMu.Unlock()
	s.closeQMPLocked()
}

// Adapter implements supervisor.RuntimeAdapter for QEMU guests over QMP.
type Adapter struct {
	*supervisor.RuntimeAdapterBase
	cfg       Config
	opMu      sync.Mutex
	mu        sync.Mutex
	gen       vmmproto.SessionGenCounter
	current   *qemuSession
	lastArgs  []string
	closedCh  chan struct{}
	closeOnce sync.Once
}

// LastLaunchArgs returns a copy of the resolved QEMU CLI arguments used in the
// latest Launch invocation.
func (a *Adapter) LastLaunchArgs() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.lastArgs...)
}

var _ supervisor.RuntimeAdapter = (*Adapter)(nil)

// New constructs a QEMU native-mode RuntimeAdapter.
func New(cfg Config) *Adapter {
	if cfg.QMPNetwork == "" {
		cfg.QMPNetwork = "unix"
	}
	if cfg.ProbeHostWindow == nil {
		cfg.ProbeHostWindow = vmmproto.DefaultHostWindowStateProbe
	}
	return &Adapter{
		RuntimeAdapterBase: supervisor.NewRuntimeAdapterBase(
			cfg.ReadyTimeout, cfg.FirstFrameTimeout, cfg.ACPIShutdownTimeout, cfg.ForceShutdownTimeout,
			defaultReadyTimeout, defaultFirstFrameTimeout, defaultACPIShutdownTimeout, defaultForceShutdownTimeout,
			cfg.VerifyOSProcessAlive,
		),
		cfg:      cfg,
		closedCh: make(chan struct{}),
	}
}

// Close unblocks any pending event delivery goroutines.
func (a *Adapter) Close() {
	a.closeOnce.Do(func() { close(a.closedCh) })
}

func (a *Adapter) sessionForGen(gen uint64) (*qemuSession, error) {
	if gen == 0 {
		return nil, driver.ErrSessionGenerationMismatch
	}
	a.mu.Lock()
	cur := a.current
	a.mu.Unlock()
	if cur == nil || cur.Gen != gen {
		return nil, driver.ErrSessionGenerationMismatch
	}
	return cur, nil
}

func (a *Adapter) peerVerifier(sess *qemuSession) func(net.Conn) error {
	return func(nc net.Conn) error {
		if sess == nil || sess.IsExited() {
			return errors.New("QEMU session already exited before QMP peer verification")
		}
		if err := verifyDefaultQMPPeer(nc, a.cfg.QMPNetwork, a.cfg.QMPAddress, sess.PID); err != nil {
			return err
		}
		if a.cfg.VerifyQMPPeer != nil {
			return a.cfg.VerifyQMPPeer(nc)
		}
		return nil
	}
}

func (a *Adapter) dialQMP(ctx context.Context, sess *qemuSession) (*qmp.Conn, error) {
	return qmp.DialVerified(ctx, a.cfg.QMPNetwork, a.cfg.QMPAddress, a.peerVerifier(sess))
}

// A probe keeps the verified connection between ticks. Shutdown can borrow it
// for a command, but releases a connection it opened itself immediately.
func (a *Adapter) withQMP(ctx context.Context, sess *qemuSession, keep bool, run func(*qmp.Conn) error) error {
	sess.qmpMu.Lock()
	defer sess.qmpMu.Unlock()
	if sess.IsExited() {
		return firstframe.ErrDisconnected
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	opened := sess.qmpConn == nil
	if opened {
		c, err := a.dialQMP(ctx, sess)
		if err != nil {
			return err
		}
		sess.qmpConn = c
	}
	err := run(sess.qmpConn)
	if err != nil || (opened && !keep) {
		sess.closeQMPLocked()
	}
	return err
}

func queryQMPStatus(ctx context.Context, c *qmp.Conn) (qmp.VMStatus, error) {
	raw, err := c.QueryContext(ctx, "query-status", nil, 3*time.Second)
	if err != nil {
		return qmp.VMStatus{}, err
	}
	var st qmp.VMStatus
	if err := json.Unmarshal(raw, &st); err != nil {
		return qmp.VMStatus{}, fmt.Errorf("decode query-status: %w", err)
	}
	return st, nil
}

// Launch verifies optional QEMU binary SHA-256, spawns QEMU inside
// RuntimeJob, and waits for QMP handshake + status response.
func (a *Adapter) Launch(ctx context.Context, req supervisor.LaunchRequest) (supervisor.RuntimeLaunchInfo, error) {
	a.opMu.Lock()
	defer a.opMu.Unlock()

	if a.cfg.RequireFullscreen && !a.cfg.HasHostHotkeyChannel {
		return supervisor.RuntimeLaunchInfo{}, ErrNoExitHotkeyChannel
	}
	launchArgs, err := BuildLaunchArgs(a.cfg.Args, a.cfg.QMPNetwork, a.cfg.QMPAddress)
	if err != nil {
		return supervisor.RuntimeLaunchInfo{}, err
	}
	if exp := a.cfg.ExpectedBinarySHA256; exp != "" {
		if !reclaim.IsValidSHA256Hex(exp) {
			return supervisor.RuntimeLaunchInfo{}, fmt.Errorf("%w: invalid expected SHA-256 %q", ErrQEMUBinaryFingerprintMismatch, exp)
		}
		got, err := reclaim.HashFileSHA256(a.cfg.QEMUPath)
		if err != nil || got != exp {
			return supervisor.RuntimeLaunchInfo{}, fmt.Errorf("%w: got %q (err=%v), want %q", ErrQEMUBinaryFingerprintMismatch, got, err, exp)
		}
	}

	// Refuse launch if another process is already accepting connections on the
	// configured QMP endpoint (prevents hijacking an existing QEMU instance, P0-2).
	if preConn, pErr := net.DialTimeout(a.cfg.QMPNetwork, a.cfg.QMPAddress, 150*time.Millisecond); pErr == nil {
		_ = preConn.Close()
		return supervisor.RuntimeLaunchInfo{}, fmt.Errorf("%w: %s:%s", ErrQMPEndpointAlreadyInUse, a.cfg.QMPNetwork, a.cfg.QMPAddress)
	}

	launcher := a.cfg.Launcher
	if launcher == nil {
		if a.cfg.RuntimeJob == nil {
			return supervisor.RuntimeLaunchInfo{}, errors.New("qemuadapter requires Launcher or RuntimeJob")
		}
		launcher = jobLauncher{job: a.cfg.RuntimeJob, onSpawned: req.OnSpawned}
		req.OnSpawned = nil
	}

	proc, err := launcher.Launch(ctx, a.cfg.QEMUPath, launchArgs, a.cfg.VMDir)
	if err != nil {
		return supervisor.RuntimeLaunchInfo{}, fmt.Errorf("launch QEMU: %w", err)
	}

	pid, ct := supervisor.ResolveSpawnedIdentity(proc.PID(), proc)
	if err := req.PublishSpawn(proc, pid, ct); err != nil {
		return supervisor.RuntimeLaunchInfo{}, err
	}
	gen := a.gen.Next()
	sess := &qemuSession{
		RuntimeSession: supervisor.NewRuntimeSession(gen, pid, ct),
		proc:           proc,
	}
	a.mu.Lock()
	a.current = sess
	a.lastArgs = append([]string(nil), launchArgs...)
	a.mu.Unlock()
	a.SetCurrentSession(sess.RuntimeSession)

	// Single waiter goroutine reaping QEMU and reliably emitting vmm_exited.
	go func() {
		code, wErr := proc.Wait()
		sess.MarkExited(code, wErr)
		sess.closeQMP()
		supervisor.EmitPromptReliable(a.cfg.PromptSink, a.closedCh, supervisor.PromptEvent{
			Kind:       "vmm_exited",
			SessionGen: gen,
			ExitCode:   code,
		})
	}()

	info := supervisor.RuntimeLaunchInfo{
		ProcessSpawned:  true,
		SessionGen:      gen,
		VMMPID:          pid,
		CreateTime100ns: ct,
		SuspendOption: overlay.SuspendOption{
			PersistentSupported: a.cfg.SuspendSupported && a.cfg.VMStatePath != "" && a.cfg.SealSnapshot != nil,
			ParkSupported:       false,
			DisabledReason:      "QEMU 挂起需要完整快照封装路径配置，暂不启用后台暂停",
		},
	}

	// Poll QMP until handshake succeeds or ReadyTimeout/exit occurs.
	deadline := time.Now().Add(a.ReadyTimeout)
	for delay := 25 * time.Millisecond; ; delay = min(2*delay, 250*time.Millisecond) {
		if sess.IsExited() {
			code, wErr, _ := sess.ExitResult()
			return info, fmt.Errorf("QEMU exited before QMP ready (code=%d): %v", code, wErr)
		}
		if err := ctx.Err(); err != nil {
			return info, err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return info, fmt.Errorf("timed out waiting %s for QEMU QMP ready at %s", a.ReadyTimeout, a.cfg.QMPAddress)
		}
		dialCtx, cancel := context.WithTimeout(ctx, min(time.Second, remaining))
		c, dErr := a.dialQMP(dialCtx, sess)
		if dErr == nil {
			_, qErr := queryQMPStatus(dialCtx, c)
			_ = c.Close()
			cancel()
			if qErr == nil {
				return info, nil
			}
		} else {
			cancel()
		}
		select {
		case <-sess.ExitDone:
		case <-ctx.Done():
			return info, ctx.Err()
		case <-time.After(min(delay, time.Until(deadline))):
		}
	}
}

// AbortUnready kills an unready QEMU process.
func (a *Adapter) AbortUnready(_ context.Context) error {
	a.mu.Lock()
	cur := a.current
	a.mu.Unlock()
	if cur == nil || cur.proc == nil {
		return nil
	}
	return cur.proc.Kill()
}

// WaitFirstFrame runs FirstFrameGate in explicit ModeHeuristicFallback, probing
// BOTH QMP query-status (running) AND independent host window visibility/fullscreen.
func (a *Adapter) WaitFirstFrame(ctx context.Context, sessionGen uint64) (firstframe.Result, error) {
	return a.waitFirstFrame(ctx, sessionGen, 0)
}

func (a *Adapter) waitFirstFrame(ctx context.Context, sessionGen uint64, pollInterval time.Duration) (firstframe.Result, error) {
	sess, err := a.sessionForGen(sessionGen)
	if err != nil {
		return firstframe.Result{}, err
	}
	defer sess.closeQMP()
	return firstframe.Wait(ctx, firstframe.Config{
		SupportsFirstFrameEvent: false, // QEMU uses explicit heuristic fallback per v1.5 §8
		RequireFullscreen:       a.cfg.RequireFullscreen,
		Timeout:                 a.FirstFrameTimeout,
		PollInterval:            pollInterval,
		Probe: func(pCtx context.Context) (firstframe.ProbeSnapshot, error) {
			var st qmp.VMStatus
			// Bound even a stalled greeting or query independently of the gate.
			queryCtx, cancel := context.WithTimeout(pCtx, time.Second)
			probeErr := a.withQMP(queryCtx, sess, true, func(c *qmp.Conn) error {
				var err error
				st, err = queryQMPStatus(queryCtx, c)
				return err
			})
			cancel()
			if probeErr != nil {
				if sess.IsExited() {
					return firstframe.ProbeSnapshot{}, firstframe.ErrDisconnected
				}
				return firstframe.ProbeSnapshot{}, probeErr
			}
			_, visible, full := a.cfg.ProbeHostWindow(sess.PID)
			if sess.IsExited() {
				return firstframe.ProbeSnapshot{}, firstframe.ErrDisconnected
			}
			return firstframe.ProbeSnapshot{
				WindowGen:            1,
				Width:                1280,
				Height:               720,
				Active:               st.Running,
				FrameCount:           1,
				WindowCreated:        visible,
				WindowVisible:        visible,
				FullscreenLayoutDone: full,
				FullscreenPresented:  full,
			}, nil
		},
	})
}

// RequestGracefulShutdown sends at most ONE QMP system_powerdown per session.
func (a *Adapter) RequestGracefulShutdown(ctx context.Context, sessionGen uint64) (supervisor.GracefulOutcome, error) {
	a.opMu.Lock()
	sess, err := a.sessionForGen(sessionGen)
	if err != nil {
		a.opMu.Unlock()
		return supervisor.GracefulNotSent, err
	}
	outcome, err := a.sendPowerdown(ctx, sess)
	a.opMu.Unlock()
	if err != nil || sess.IsExited() {
		return outcome, err
	}
	// ForceStop must be able to escalate while ACPI is awaiting guest exit.
	_, err = supervisor.WaitGracefulSessionExit(ctx, sess.RuntimeSession, a.ACPIShutdownTimeout)
	return outcome, err
}

func (a *Adapter) sendPowerdown(ctx context.Context, sess *qemuSession) (supervisor.GracefulOutcome, error) {
	if sess.IsExited() {
		return supervisor.GracefulSentAck, nil
	}
	if !sess.acpiClaimed.CompareAndSwap(false, true) {
		return supervisor.GracefulIndeterminate, nil
	}
	attempted := false
	err := a.withQMP(ctx, sess, false, func(c *qmp.Conn) error {
		attempted = true
		return c.ExecuteContext(ctx, "system_powerdown", nil, 5*time.Second)
	})
	if err == nil {
		return supervisor.GracefulSentAck, nil
	}
	if attempted && qmp.IsTransportError(err) {
		return supervisor.GracefulIndeterminate, nil
	}
	sess.acpiClaimed.Store(false)
	return supervisor.GracefulNotSent, err
}

// ForceStop verifies sessionGen under opMu, sends QMP quit, then falls back to Kill.
func (a *Adapter) ForceStop(ctx context.Context, sessionGen uint64) error {
	a.opMu.Lock()
	defer a.opMu.Unlock()
	sess, err := a.sessionForGen(sessionGen)
	if err != nil {
		return err
	}
	if sess.IsExited() {
		return nil
	}
	_ = a.withQMP(ctx, sess, false, func(c *qmp.Conn) error {
		return c.ExecuteContext(ctx, "quit", nil, 3*time.Second)
	})
	timer := time.NewTimer(a.ForceShutdownTimeout)
	defer timer.Stop()
	select {
	case <-sess.ExitDone:
		return nil
	case <-timer.C:
		if err := sess.proc.Kill(); err != nil {
			return err
		}
		select {
		case <-sess.ExitDone:
			return nil
		case <-time.After(a.ForceShutdownTimeout):
			return supervisor.ErrVMMExitUnconfirmed
		}
	}
}

// Suspend runs QMP mapped-ram SuspendToFile when explicitly configured,
// returning ErrSuspendIndeterminate on ambiguous migration/transport failure so
// Supervisor verifies process & lock state before allowing discard/cold-start.
func (a *Adapter) Suspend(ctx context.Context, sessionGen uint64, park bool) error {
	sess, err := a.sessionForGen(sessionGen)
	if err != nil {
		return err
	}
	if park {
		return errors.New("QEMU background park is disabled")
	}
	if !a.cfg.SuspendSupported || a.cfg.VMStatePath == "" || a.cfg.SealSnapshot == nil {
		return errors.New("QEMU persistent suspend is not configured")
	}
	if a.cfg.QMPNetwork != "unix" {
		return fmt.Errorf("QEMU persistent suspend requires unix QMP socket, got %q", a.cfg.QMPNetwork)
	}
	err = qmp.SuspendToFile(ctx, qmp.VMEndpoint{Socket: a.cfg.QMPAddress, Verify: a.peerVerifier(sess)}, a.cfg.VMDir, a.cfg.VMStatePath, nil, nil, a.cfg.SealSnapshot)
	if err != nil {
		if !errors.Is(err, qmp.ErrIncompleteSuspend) {
			return fmt.Errorf("%w: %v", supervisor.ErrSuspendIndeterminate, err)
		}
		return err
	}
	return nil
}
