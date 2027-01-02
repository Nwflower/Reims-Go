package fyrun

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/pkg/atomicfile"
)

const (
	// ExitCodeClean is FyRun's exit code on a normal guest shutdown.
	ExitCodeClean = 0
	// ExitCodeReboot is FyRun's exit code when the guest requests a reboot.
	ExitCodeReboot = 10

	DefaultMaxRapidRestarts   = 5
	DefaultRapidRestartWindow = 60 * time.Second
	DefaultRebootDelay        = 250 * time.Millisecond
	DefaultKillWaitTimeout    = 5 * time.Second
)

// ManagedProcess represents a single launched FyRun child process managed by Supervisor.
type ManagedProcess interface {
	State() RuntimeState
	Wait() (exitCode int, err error)
	Kill() error
}

// LaunchFunc launches one FyRun child process for the given 1-based attempt number.
type LaunchFunc func(ctx context.Context, attempt int) (ManagedProcess, error)

// Supervisor monitors a launched FyRun process, relaunches it on guest reboot
// exit code 10 within the rapid-restart budget, updates fyrun.state.json on
// each launch, and removes fyrun.state.json on termination.
type Supervisor struct {
	VMDir              string
	MaxRapidRestarts   int
	RapidRestartWindow time.Duration
	RebootDelay        time.Duration
	KillWaitTimeout    time.Duration
	Launch             LaunchFunc
	OnStateChange      func(state RuntimeState, attempt int)
	Now                func() time.Time
	WriteState         func(path string, value any, perm os.FileMode) error
	// LockCleanup serializes compare-and-remove with a replacement launch.
	LockCleanup func(context.Context, string) (func(), error)
}

// SupervisorResult summarizes a completed supervision session.
type SupervisorResult struct {
	Launches     int
	Reboots      int
	LastExitCode int
}

// ExecLauncher launches real OS FyRun subprocesses with host.HideConsole,
// log redirection, and optional control-plane readiness checks.
type ExecLauncher struct {
	Executable      string
	Args            []string
	Dir             string
	Env             []string
	Endpoint        string
	Headless        bool
	LogPath         string
	SerialLog       string
	ReadyTimeout    time.Duration // when > 0 and Endpoint != "", waits for RPC ping before returning
	KillWaitTimeout time.Duration

	processCreateTime func(uint32) (int64, bool)
}

type execManagedProcess struct {
	cmd     *exec.Cmd
	state   RuntimeState
	logFile *os.File

	waitOnce sync.Once
	waitCode int
	waitErr  error
}

func (p *execManagedProcess) State() RuntimeState { return p.state }

func (p *execManagedProcess) Wait() (int, error) {
	p.waitOnce.Do(func() {
		err := p.cmd.Wait()
		if p.logFile != nil {
			_ = p.logFile.Close()
		}
		if err == nil {
			p.waitCode = ExitCodeClean
			return
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			p.waitCode = exitErr.ExitCode()
			return
		}
		p.waitCode = -1
		p.waitErr = err
	})
	return p.waitCode, p.waitErr
}

func (p *execManagedProcess) Kill() error {
	return killVerifiedProcess(p.state.PID, p.state.CreatedAt)
}

// Launch starts one OS subprocess for the given 1-based supervision attempt.
func (l ExecLauncher) Launch(ctx context.Context, attempt int) (ManagedProcess, error) {
	var logFile *os.File
	if l.LogPath != "" {
		if err := os.MkdirAll(filepath.Dir(l.LogPath), 0o700); err != nil {
			return nil, err
		}
		flags := os.O_CREATE | os.O_WRONLY | os.O_APPEND
		if attempt == 1 {
			flags = os.O_CREATE | os.O_WRONLY | os.O_TRUNC
			if l.SerialLog != "" {
				_ = os.Remove(l.SerialLog)
			}
		}
		var err error
		logFile, err = os.OpenFile(l.LogPath, flags, 0o600)
		if err != nil {
			return nil, err
		}
	}

	cmd := exec.Command(l.Executable, l.Args...)
	host.HideConsole(cmd)
	cmd.Dir = l.Dir
	if len(l.Env) > 0 {
		cmd.Env = l.Env
	}
	if logFile != nil {
		if attempt > 1 {
			_, _ = fmt.Fprintln(logFile, "[Reims-Go] FyRun reboot")
		}
		cmd.Stdout = logFile
		cmd.Stderr = logFile
	}
	if err := cmd.Start(); err != nil {
		if logFile != nil {
			_ = logFile.Close()
		}
		return nil, fmt.Errorf("start FyRun process (attempt %d): %w", attempt, err)
	}
	pid := cmd.Process.Pid
	createTime := l.processCreateTime
	if createTime == nil {
		createTime = host.ProcessCreateTime
	}
	killWait := l.KillWaitTimeout
	if killWait <= 0 {
		killWait = DefaultKillWaitTimeout
	}
	createdAt, ok := createTime(uint32(pid))
	if !ok || createdAt <= 0 {
		killErr := cmd.Process.Kill()
		if errors.Is(killErr, os.ErrProcessDone) {
			killErr = nil
		}
		waitErr := waitExecProcessBounded(cmd, logFile, killWait)
		return nil, errors.Join(fmt.Errorf("cannot verify FyRun process creation time (attempt %d)", attempt), killErr, waitErr)
	}
	proc := &execManagedProcess{
		cmd:     cmd,
		logFile: logFile,
		state: RuntimeState{
			PID:       pid,
			CreatedAt: createdAt,
			Endpoint:  l.Endpoint,
			Headless:  l.Headless,
			LogPath:   l.LogPath,
			SerialLog: l.SerialLog,
		},
	}
	if l.ReadyTimeout > 0 && l.Endpoint != "" {
		if err := waitControlReady(ctx, l.Endpoint, pid, createdAt, l.ReadyTimeout); err != nil {
			killErr := proc.Kill()
			waitErr := waitManagedBounded(proc, killWait)
			return nil, errors.Join(fmt.Errorf("FyRun control handshake failed (attempt %d): %w", attempt, err), killErr, waitErr)
		}
	}
	return proc, nil
}

// Run supervises the configured FyRun process until clean shutdown, fatal exit,
// max rapid reboot exhaustion, or context cancellation.
func (s *Supervisor) Run(ctx context.Context) (SupervisorResult, error) {
	if s.VMDir == "" {
		return SupervisorResult{}, errors.New("supervisor requires VMDir")
	}
	if s.Launch == nil {
		return SupervisorResult{}, errors.New("supervisor requires Launch callback")
	}
	maxRapid := s.MaxRapidRestarts
	if maxRapid <= 0 {
		maxRapid = DefaultMaxRapidRestarts
	}
	rapidWindow := s.RapidRestartWindow
	if rapidWindow == 0 {
		rapidWindow = DefaultRapidRestartWindow
	}
	rebootDelay := s.RebootDelay
	if rebootDelay < 0 {
		rebootDelay = 0
	}
	killWait := s.KillWaitTimeout
	if killWait <= 0 {
		killWait = DefaultKillWaitTimeout
	}
	now := s.Now
	if now == nil {
		now = time.Now
	}
	writeState := s.WriteState
	if writeState == nil {
		writeState = atomicfile.WriteJSON
	}

	statePath := filepath.Join(s.VMDir, stateFileName)
	var (
		res           SupervisorResult
		rapidRestarts int
		lastState     RuntimeState
		hasState      bool
	)
	clearOwnedState := func() {
		if hasState {
			if s.LockCleanup != nil {
				unlock, err := s.LockCleanup(ctx, s.VMDir)
				if err != nil {
					return
				}
				defer unlock()
			}
			removeStateIfOwned(statePath, lastState.PID, lastState.CreatedAt)
			hasState = false
		}
	}

	for {
		if err := ctx.Err(); err != nil {
			clearOwnedState()
			return res, err
		}

		attempt := res.Launches + 1
		startAt := now()
		proc, err := s.Launch(ctx, attempt)
		if err != nil {
			clearOwnedState()
			return res, err
		}
		res.Launches = attempt

		st := proc.State()
		if err := persistStateOrKill(statePath, st, writeState, func(int, int64) error {
			killErr := proc.Kill()
			if killErr != nil && !errors.Is(killErr, os.ErrProcessDone) {
				return killErr
			}
			return waitManagedBounded(proc, killWait)
		}); err != nil {
			clearOwnedState()
			return res, err
		}
		lastState = st
		hasState = true
		if s.OnStateChange != nil {
			s.OnStateChange(st, attempt)
		}

		code, waitErr, cancelled := waitProcessOrContext(ctx, proc, killWait)
		res.LastExitCode = code
		if cancelled {
			if waitErr == nil || !isProcessAlive(lastState.PID, lastState.CreatedAt) {
				clearOwnedState()
			}
			return res, errors.Join(ctx.Err(), waitErr)
		}
		if waitErr != nil {
			clearOwnedState()
			return res, fmt.Errorf("FyRun process wait failed (attempt %d): %w", attempt, waitErr)
		}
		if code == ExitCodeClean || code == ExitCodeReboot && forcedStop(s.VMDir, st) {
			clearOwnedState()
			return res, nil
		}
		if code != ExitCodeReboot {
			clearOwnedState()
			return res, fmt.Errorf("FyRun exited with code %d", code)
		}

		if err := ctx.Err(); err != nil {
			clearOwnedState()
			return res, err
		}
		if rapidWindow > 0 && now().Sub(startAt) >= rapidWindow {
			rapidRestarts = 1
		} else {
			rapidRestarts++
		}
		if rapidRestarts > maxRapid {
			clearOwnedState()
			return res, fmt.Errorf("FyRun exceeded max rapid reboot restarts (%d within %s)", maxRapid, rapidWindow)
		}
		res.Reboots++

		if rebootDelay > 0 {
			timer := time.NewTimer(rebootDelay)
			select {
			case <-ctx.Done():
				timer.Stop()
				clearOwnedState()
				return res, ctx.Err()
			case <-timer.C:
			}
		}
	}
}

type waitOutcome struct {
	code int
	err  error
}

func waitExecProcessBounded(cmd *exec.Cmd, logFile *os.File, timeout time.Duration) error {
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		if logFile != nil {
			_ = logFile.Close()
		}
		close(done)
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return nil
	case <-timer.C:
		return fmt.Errorf("timed out waiting %s for FyRun process to exit", timeout)
	}
}

func waitManagedBounded(proc ManagedProcess, timeout time.Duration) error {
	done := make(chan struct{})
	go func() {
		_, _ = proc.Wait()
		close(done)
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return nil
	case <-timer.C:
		return fmt.Errorf("timed out waiting %s for FyRun process to exit", timeout)
	}
}

func waitProcessOrContext(ctx context.Context, proc ManagedProcess, killWait time.Duration) (code int, err error, cancelled bool) {
	ch := make(chan waitOutcome, 1)
	go func() {
		c, e := proc.Wait()
		ch <- waitOutcome{code: c, err: e}
	}()
	select {
	case out := <-ch:
		return out.code, out.err, false
	case <-ctx.Done():
		killErr := proc.Kill()
		if killErr != nil && !errors.Is(killErr, os.ErrProcessDone) {
			select {
			case out := <-ch:
				return out.code, out.err, true
			default:
				return -1, killErr, true
			}
		}
		if killWait <= 0 {
			killWait = DefaultKillWaitTimeout
		}
		timer := time.NewTimer(killWait)
		defer timer.Stop()
		select {
		case out := <-ch:
			return out.code, out.err, true
		case <-timer.C:
			return -1, fmt.Errorf("timed out waiting %s for FyRun process to exit after kill", killWait), true
		}
	}
}

func tailFyRunError(logPath string) string {
	raw, err := os.ReadFile(logPath)
	if err != nil {
		return ""
	}
	lines := strings.Split(host.RedactText(string(raw)), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if line := strings.TrimSpace(lines[i]); line != "" {
			if len(line) > 240 {
				return line[:240] + "…"
			}
			return line
		}
	}
	return ""
}
