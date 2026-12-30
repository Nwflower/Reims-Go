package plugin

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/plugin/sidecarproc"
	"github.com/Nwflower/reims-go/pkg/pluginproto"
)

// SidecarOptions configures an L3 supervised child process (§8).
type SidecarOptions struct {
	Sandbox        string
	Now            func() time.Time // crash window clock, defaults to time.Now
	PluginID       string
	ExePath        string
	Args           []string
	DataDir        string
	QueryWorkDir   string // disposable cwd for read-only host queries
	AppDataRoot    string
	Broker         *Broker
	Registry       *Registry
	IdleTimeout    time.Duration // 0 = no idle shutdown
	MemLimitBytes  uintptr       // optional Windows Job Object memory cap
	MaxRestarts    int           // circuit breaker threshold (default 3)
	ExtraHandlers  map[string]RPCRequestHandler
	DownloaderHub  *downloaderProgressHub
	LocaleProvider func() (string, []string, map[string]string) // returns (locale, fallbackChain, mergedBundle)
	// OnExit runs whenever a Sidecar process goes away, whether it crashed or
	// was stopped, so the embedder can undo state only that process could undo.
	OnExit func()
}

type sidecarInstance struct {
	cmd        *exec.Cmd
	job        *sidecarproc.SidecarJob
	rpc        *RPCConn
	stdin      io.WriteCloser
	exited     chan struct{}
	inFlight   atomic.Int32
	probeFails atomic.Int32
}

// SidecarSupervisor manages the lifecycle of one per-plugin Sidecar process:
// lazy start, Windows Job Object containment, Content-Length JSON-RPC 2.0
// handshake, stderr log collection, exponential backoff restart + circuit
// breaker, graceful reload, and idle reclamation (§8).
type SidecarSupervisor struct {
	opts SidecarOptions

	startMu      sync.Mutex
	mu           sync.Mutex
	cur          *sidecarInstance
	stopped      bool
	crashes      []time.Time
	lastActivity time.Time
	idleCancel   context.CancelFunc
	capabilities map[string]any
}

func NewSidecarSupervisor(opts SidecarOptions) *SidecarSupervisor {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.MaxRestarts <= 0 {
		opts.MaxRestarts = 3
	}
	return &SidecarSupervisor{
		opts:         opts,
		lastActivity: time.Now(),
	}
}

const crashWindow = 10 * time.Minute

// Caller holds mu. Both handshake failures and unexpected exits use this window.
func (s *SidecarSupervisor) recentCrashes(now time.Time, record bool) int {
	for len(s.crashes) > 0 && now.Sub(s.crashes[0]) >= crashWindow {
		s.crashes = s.crashes[1:]
	}
	if record {
		s.crashes = append(s.crashes, now)
		if len(s.crashes) > s.opts.MaxRestarts {
			s.crashes = s.crashes[1:]
		}
	}
	return len(s.crashes)
}

// EnsureStarted lazily launches the Sidecar process and performs the
// `plugin/initialize` handshake (§8).
func (s *SidecarSupervisor) EnsureStarted(ctx context.Context) error {
	s.startMu.Lock()
	defer s.startMu.Unlock()

	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return errors.New("sidecar supervisor stopped")
	}
	if s.cur != nil {
		select {
		case <-s.cur.exited:
			s.cur = nil
		default:
			s.lastActivity = time.Now()
			s.mu.Unlock()
			return nil
		}
	}
	now := s.opts.Now()
	crashes := s.recentCrashes(now, false)
	if crashes >= s.opts.MaxRestarts {
		s.mu.Unlock()
		return fmt.Errorf("sidecar %s circuit-broken after %d crashes", s.opts.PluginID, crashes)
	}
	// Exponential backoff after prior crash.
	backoff := time.Duration(0)
	if crashes > 0 {
		backoff = time.Duration(200*(1<<min(crashes-1, 8))) * time.Millisecond
		if elapsed := now.Sub(s.crashes[crashes-1]); elapsed < backoff {
			backoff -= elapsed
		} else {
			backoff = 0
		}
	}
	s.mu.Unlock()

	if backoff > 0 {
		select {
		case <-time.After(backoff):
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	inst, caps, err := s.spawnInstance(ctx)
	if err != nil {
		// Count start/handshake failures toward circuit breaker so broken sidecars
		// don't spin infinitely on every hook call.
		s.mu.Lock()
		if !s.stopped {
			crashes := s.recentCrashes(s.opts.Now(), true)
			s.mu.Unlock()
			if crashes >= s.opts.MaxRestarts && s.opts.Registry != nil {
				s.opts.Registry.MarkFailed(s.opts.PluginID, fmt.Sprintf("sidecar failed to start %d times: %v", crashes, err))
			}
		} else {
			s.mu.Unlock()
		}
		return err
	}

	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		s.terminateInstance(inst)
		return errors.New("sidecar stopped during startup")
	}
	s.cur = inst
	s.capabilities = caps
	s.lastActivity = time.Now()
	if s.opts.IdleTimeout > 0 && s.idleCancel == nil {
		idleCtx, cancel := context.WithCancel(context.Background())
		s.idleCancel = cancel
		go s.idleWatchLoop(idleCtx)
	}
	s.mu.Unlock()
	return nil
}

func (s *SidecarSupervisor) spawnInstance(ctx context.Context) (*sidecarInstance, map[string]any, error) {
	cmd := exec.Command(s.opts.ExePath, s.opts.Args...)
	if err := s.opts.setWorkingDirectory(cmd); err != nil {
		return nil, nil, err
	}
	sidecarproc.ConfigureSidecarCmd(cmd)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, nil, err
	}

	job, err := sidecarproc.NewSidecarJob(s.opts.MemLimitBytes)
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stderr.Close()
		return nil, nil, err
	}

	cleanup, err := sidecarproc.Start(cmd, job, s.opts.Sandbox, s.opts.PluginID)
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stderr.Close()
		job.Close()
		return nil, nil, fmt.Errorf("start sidecar %s: %w", s.opts.PluginID, err)
	}

	rpcConn := sidecarproc.NewRPCConn(stdout, stdin)
	s.registerReverseHostAPI(rpcConn)

	inst := &sidecarInstance{
		cmd:    cmd,
		job:    job,
		rpc:    rpcConn,
		stdin:  stdin,
		exited: make(chan struct{}),
	}

	// Collect stderr into rotated plugin audit log using bufio.Reader so lines
	// >64 KiB are truncated and drained instead of wedging the pipe.
	stderrDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		const maxLineBytes = 8 * 1024
		br := bufio.NewReaderSize(stderr, 16*1024)
		var buf []byte
		truncated := false
		for {
			chunk, isPrefix, err := br.ReadLine()
			if len(chunk) > 0 {
				if len(buf) < maxLineBytes {
					remain := maxLineBytes - len(buf)
					if len(chunk) > remain {
						buf = append(buf, chunk[:remain]...)
						truncated = true
					} else {
						buf = append(buf, chunk...)
					}
				} else {
					truncated = true
				}
			}
			if !isPrefix && (len(buf) > 0 || err != nil) {
				if len(buf) > 0 && s.opts.Broker != nil {
					line := string(buf)
					if truncated {
						line += "…(truncated)"
					}
					s.opts.Broker.Audit(s.opts.PluginID, "STDERR", line)
				}
				buf = buf[:0]
				truncated = false
			}
			if err != nil {
				return
			}
		}
	}()

	// StdoutPipe and StderrPipe must be drained before Wait closes their handles.
	go func() {
		<-rpcConn.Done()
		<-stderrDone
		err := cmd.Wait()
		if cleanup != nil {
			cleanup()
		}
		rpcConn.Close()
		job.Close()
		<-rpcConn.WriterDone()
		close(inst.exited)
		s.onInstanceExit(inst, err)
	}()

	// Handshake: plugin/initialize exchanging pluginApi version & capabilities.
	initCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var initResp struct {
		PluginAPI    string         `json:"pluginApi"`
		Capabilities map[string]any `json:"capabilities"`
	}
	initParams := map[string]any{
		"pluginId":  s.opts.PluginID,
		"pluginApi": PluginAPIVersion,
		"uiApi":     UIAPIVersion,
		"bridgeApi": BridgeAPIVersion,
		"features":  rpcConn.RegisteredFeatures(HostFeatures()),
		"dataDir":   s.opts.DataDir,
	}
	if s.opts.Sandbox != "" {
		initParams["sandbox"] = s.opts.Sandbox
		delete(initParams, "dataDir")
	}
	if s.opts.AppDataRoot != "" && s.opts.Sandbox == "" {
		initParams["appDataRoot"] = s.opts.AppDataRoot
	}
	if s.opts.LocaleProvider != nil {
		loc, chain, bundle := s.opts.LocaleProvider()
		if loc != "" {
			initParams["locale"] = loc
		}
		if len(chain) > 0 {
			initParams["fallbackChain"] = chain
		}
		if len(bundle) > 0 {
			initParams["l10nBundle"] = bundle
		}
	}
	err = rpcConn.Call(initCtx, "plugin/initialize", initParams, &initResp)
	if err == nil {
		err = pluginproto.CheckPluginAPI(PluginAPIVersion, initResp.PluginAPI)
	}
	if err != nil {
		s.terminateInstance(inst)
		return nil, nil, fmt.Errorf("sidecar %s handshake failed: %w", s.opts.PluginID, err)
	}
	return inst, initResp.Capabilities, nil
}

// ReverseHostAPIMethods lists the supervisor's host methods, excluding the
// embedder's ExtraHandlers, in registration order.
func ReverseHostAPIMethods() []string {
	return slices.Sorted(maps.Keys((&SidecarSupervisor{}).reverseHostAPIHandlers()))
}

// brokerHostHandlers serves both in-process plugins and sidecars. The caller
// authorizes each request against the Host API catalog before dispatch.
func brokerHostHandlers(pid string, broker *Broker) map[string]RPCRequestHandler {
	return map[string]RPCRequestHandler{
		"host/notify": func(_ context.Context, raw json.RawMessage) (any, error) {
			if broker == nil {
				return nil, errors.New("broker unavailable")
			}
			req, err := pluginproto.DecodeParams[pluginproto.NotifyParams]("host/notify", raw, false)
			if err != nil {
				return nil, err
			}
			return pluginproto.OKResult{OK: true}, broker.notifyChecked(pid, req.Title, req.Body)
		},
		"host/audit": func(_ context.Context, raw json.RawMessage) (any, error) {
			req, err := pluginproto.DecodeParams[pluginproto.AuditParams]("host/audit", raw, false)
			if err != nil {
				return nil, err
			}
			if broker != nil {
				broker.Audit(pid, "PLUGIN", req.Message)
			}
			return pluginproto.OKResult{OK: true}, nil
		},
	}
}

func (s *SidecarSupervisor) reverseHostAPIHandlers() map[string]RPCRequestHandler {
	pid, broker := s.opts.PluginID, s.opts.Broker
	handlers := brokerHostHandlers(pid, broker)
	maps.Copy(handlers, map[string]RPCRequestHandler{
		"host/downloader.progress": func(ctx context.Context, raw json.RawMessage) (any, error) {
			if s.opts.DownloaderHub == nil {
				return nil, fmt.Errorf("plugin %q is not an active downloader", pid)
			}
			return s.opts.DownloaderHub.handleRPC(ctx, raw)
		},
		"host/vm.spawn": func(ctx context.Context, raw json.RawMessage) (any, error) {
			if broker == nil {
				return nil, errors.New("broker unavailable")
			}
			req, err := pluginproto.DecodeParams[pluginproto.SpawnParams]("host/vm.spawn", raw, false)
			if err != nil {
				return nil, err
			}
			root, err := os.OpenRoot(filepath.Dir(broker.layout.Root))
			if err != nil {
				return nil, err
			}
			defer root.Close()
			release, err := config.LockDataFolder(root, false, config.MigrationBusy(""))
			if err != nil {
				return nil, err
			}
			defer release()
			ref := VMRef{Name: req.VMName}
			if req.Ref != nil {
				ref = *req.Ref
				if ref.Name == "" {
					ref.Name = req.VMName
				}
			}
			vmPID, err := broker.spawnManagedVMProcessChecked(ctx, pid, ref, req.ExePath, req.Args, req.WorkDir, req.Env)
			if err != nil {
				return nil, err
			}
			return pluginproto.SpawnResult{PID: vmPID}, nil
		},
		"host/vm.stop": func(_ context.Context, raw json.RawMessage) (any, error) {
			if broker == nil {
				return nil, errors.New("broker unavailable")
			}
			req, err := pluginproto.DecodeParams[pluginproto.ProcessParams]("host/vm.stop", raw, false)
			if err != nil {
				return nil, err
			}
			if req.Ref != nil {
				return pluginproto.OKResult{OK: true}, broker.stopManagedVMProcessByRefChecked(pid, *req.Ref)
			}
			return pluginproto.OKResult{OK: true}, broker.stopManagedVMProcessChecked(pid, req.PID)
		},
		"host/vm.isRunning": func(_ context.Context, raw json.RawMessage) (any, error) {
			if broker == nil {
				return pluginproto.IsRunningResult{Running: false}, nil
			}
			req, err := pluginproto.DecodeParams[pluginproto.ProcessParams]("host/vm.isRunning", raw, false)
			if err != nil {
				return nil, err
			}
			if req.Ref != nil {
				return pluginproto.IsRunningResult{Running: broker.IsManagedVMRunningForPlugin(pid, *req.Ref)}, nil
			}
			return pluginproto.IsRunningResult{Running: broker.IsManagedProcessRunningForPlugin(pid, req.PID)}, nil
		},
		"host/vm.reportState": func(_ context.Context, raw json.RawMessage) (any, error) {
			if broker == nil {
				return nil, errors.New("broker unavailable")
			}
			rep, err := pluginproto.DecodeParams[pluginproto.ReportedVMState]("host/vm.reportState", raw, false)
			if err != nil {
				return nil, err
			}
			if err := broker.reportVMStateChecked(pid, rep); err != nil {
				return nil, err
			}
			return pluginproto.OKResult{OK: true}, nil
		},
	})
	return handlers
}

func (s *SidecarSupervisor) registerReverseHostAPI(conn *RPCConn) {
	pid := s.opts.PluginID
	broker := s.opts.Broker

	// Every method authorizes from the contract catalog once per request (1
	// rate-limit token), so permissions never drift and multi-permission or
	// broker-owned methods never double-charge the rate bucket.
	handlers := s.reverseHostAPIHandlers()
	for _, method := range ReverseHostAPIMethods() {
		run := handlers[method]
		conn.Handle(method, func(ctx context.Context, raw json.RawMessage) (any, error) {
			if s.opts.QueryWorkDir != "" && (method == "host/vm.spawn" || method == "host/vm.stop") {
				return nil, errors.New("read-only driver query")
			}
			spec, ok := pluginproto.Lookup(method)
			if !ok {
				return nil, &RPCError{Code: RPCMethodNotFound, Message: "method not found: " + method}
			}
			if broker != nil {
				switch {
				case method == "host/downloader.progress":
					// Progress frames are throttled per download by DownloaderHub
					// and intentionally omitted from the Host API audit log.
					if _, err := broker.CheckActive(pid); err != nil {
						return nil, err
					}
				case len(spec.Permissions) == 0:
					// Zero-permission supervisor calls (host/audit, host/vm.isRunning)
					// may be invoked synchronously during onStartup plugin/initialize
					// before Registry transitions the plugin from StateOff to StateActive.
					if err := broker.AllowStartupOrActive(pid, method); err != nil {
						return nil, err
					}
				default:
					if err := broker.AuthorizeAll(pid, method, spec.Permissions); err != nil {
						return nil, err
					}
				}
			}
			return run(ctx, raw)
		})
	}

	for method, h := range s.opts.ExtraHandlers {
		conn.Handle(method, h)
	}
}

func (s *SidecarSupervisor) onInstanceExit(inst *sidecarInstance, exitErr error) {
	s.mu.Lock()
	isCurrent := s.cur == inst
	stopped := s.stopped
	if isCurrent {
		s.cur = nil
	}
	s.mu.Unlock()
	// The process that held input is gone only when the instance that exited
	// was the live one. A zero-downtime reload retires the previous instance
	// after the replacement is already serving, so releasing there would lift
	// keys the replacement just pressed.
	if (isCurrent || stopped) && s.opts.OnExit != nil {
		s.opts.OnExit()
	}
	s.mu.Lock()
	if !stopped && isCurrent {
		crashes := s.recentCrashes(s.opts.Now(), true)
		s.mu.Unlock()
		if s.opts.Broker != nil {
			s.opts.Broker.Audit(s.opts.PluginID, "CRASH", fmt.Sprintf("sidecar exited unexpectedly (count=%d): %v", crashes, exitErr))
		}
		if crashes >= s.opts.MaxRestarts && s.opts.Registry != nil {
			s.opts.Registry.MarkFailed(s.opts.PluginID, fmt.Sprintf("sidecar crashed %d times: %v", crashes, exitErr))
		}
		return
	}
	s.mu.Unlock()
}

// Call lazily starts the Sidecar if needed and invokes a JSON-RPC 2.0 method.
func (s *SidecarSupervisor) Call(ctx context.Context, method string, params any, out any) error {
	if err := s.EnsureStarted(ctx); err != nil {
		return err
	}
	s.mu.Lock()
	inst := s.cur
	s.lastActivity = time.Now()
	s.mu.Unlock()
	if inst == nil {
		return errors.New("sidecar not running")
	}
	inst.inFlight.Add(1)
	defer inst.inFlight.Add(-1)
	return inst.rpc.Call(ctx, method, params, out)
}

// IsRunning reports whether a Sidecar child process is currently alive.
func (s *SidecarSupervisor) IsRunning() bool {
	s.mu.Lock()
	inst := s.cur
	s.mu.Unlock()
	if inst == nil {
		return false
	}
	select {
	case <-inst.exited:
		return false
	default:
		return true
	}
}

// PID returns the current Sidecar child process ID (0 if not running).
func (s *SidecarSupervisor) PID() int {
	s.mu.Lock()
	inst := s.cur
	s.mu.Unlock()
	if inst == nil || inst.cmd == nil || inst.cmd.Process == nil {
		return 0
	}
	return inst.cmd.Process.Pid
}

func (s *SidecarSupervisor) idleWatchLoop(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.mu.Lock()
			inst := s.cur
			idle := time.Since(s.lastActivity)
			timeout := s.opts.IdleTimeout
			_, hasDriverCap := s.capabilities["driver"]
			shouldCheck := inst != nil && timeout > 0 && idle >= timeout && inst.inFlight.Load() == 0
			if !shouldCheck {
				s.mu.Unlock()
				continue
			}
			if !hasDriverCap {
				s.cur = nil
				s.mu.Unlock()
				s.terminateInstance(inst)
				continue
			}
			s.mu.Unlock()

			// Perform the bounded probe completely outside s.mu, then re-verify
			// that s.cur is still the exact same instance before clearing or terminating.
			active := s.hasActiveDriverSessions(ctx, inst)

			s.mu.Lock()
			if s.cur != inst {
				s.mu.Unlock()
				continue
			}
			if active || inst.inFlight.Load() > 0 || time.Since(s.lastActivity) < s.opts.IdleTimeout {
				if active {
					s.lastActivity = time.Now()
				}
				s.mu.Unlock()
				continue
			}
			s.cur = nil
			s.mu.Unlock()
			s.terminateInstance(inst)
		}
	}
}

const maxIdleProbeFailures = 3

// OwnsProcess reports whether pid is kernel-verified to belong to the currently
// running sidecar instance (its own PID or a child process inside its job/pgid).
func (s *SidecarSupervisor) OwnsProcess(pid uint32) bool {
	if s == nil || pid == 0 {
		return false
	}
	s.mu.Lock()
	inst := s.cur
	s.mu.Unlock()
	if inst == nil {
		return false
	}
	select {
	case <-inst.exited:
		return false
	default:
	}
	if inst.cmd != nil && inst.cmd.Process != nil && uint32(inst.cmd.Process.Pid) == pid {
		return true
	}
	return inst.job != nil && inst.job.ContainsPID(pid)
}

func (s *SidecarSupervisor) hasActiveDriverSessions(ctx context.Context, inst *sidecarInstance) bool {
	if inst == nil || inst.rpc == nil {
		return false
	}
	probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var resp struct {
		Active bool `json:"active"`
	}
	if err := inst.rpc.Call(probeCtx, "driver/hasActiveSessions", nil, &resp); err != nil {
		// Explicit MethodNotFound means the sidecar does not opt into active-session keepalive.
		var rpcErr *RPCError
		if errors.As(err, &rpcErr) && rpcErr.Code == RPCMethodNotFound {
			return false
		}
		select {
		case <-inst.exited:
			return false
		default:
		}
		// Bound consecutive probe failures so an unresponsive/hung sidecar is still reclaimed.
		if inst.probeFails.Add(1) >= maxIdleProbeFailures {
			return false
		}
		return true
	}
	inst.probeFails.Store(0)
	return resp.Active
}

func (s *SidecarSupervisor) terminateInstance(inst *sidecarInstance) {
	if inst == nil {
		return
	}
	const gracePeriod = 800 * time.Millisecond
	const reapReserve = time.Second
	end := time.Now().Add(gracePeriod + reapReserve)
	total, cancelTotal := context.WithDeadline(context.Background(), end)
	defer cancelTotal()
	grace, cancelGrace := context.WithDeadline(total, end.Add(-reapReserve))
	defer cancelGrace()

	_ = inst.rpc.Notify(grace, "plugin/shutdown", nil)
	_ = inst.rpc.FinishWrites(grace)
	select {
	case <-inst.rpc.WriterDone():
		if inst.stdin != nil {
			_ = inst.stdin.Close()
		}
		select {
		case <-inst.exited:
			return
		case <-grace.Done():
		}
	case <-grace.Done():
	}
	inst.rpc.Close()
	inst.job.Close()
	if inst.job == nil && inst.cmd != nil && inst.cmd.Process != nil {
		_ = inst.cmd.Process.Kill()
	}
	select {
	case <-inst.exited:
	case <-total.Done():
	}
}

// NotifyIfRunning sends a fire-and-forget JSON-RPC notification only when the
// Sidecar process is currently alive (never waking an idle Sidecar).
func (s *SidecarSupervisor) NotifyIfRunning(method string, params any) {
	s.mu.Lock()
	inst := s.cur
	s.mu.Unlock()
	if inst == nil {
		return
	}
	select {
	case <-inst.exited:
		return
	default:
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	_ = inst.rpc.Notify(ctx, method, params)
}

// Stop terminates the Sidecar and its entire Job Object process tree cleanly.
func (s *SidecarSupervisor) Stop() {
	s.mu.Lock()
	s.stopped = true
	inst := s.cur
	s.cur = nil
	cancel := s.idleCancel
	s.idleCancel = nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.terminateInstance(inst)
}
