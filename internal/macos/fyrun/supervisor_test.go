package fyrun

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestSupervisorHelperProcess acts as a fake FyRun binary for subprocess tests.
func TestSupervisorHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_FYRUN_SUPERVISOR_HELPER") != "1" {
		return
	}
	counterFile := os.Getenv("FYRUN_TEST_COUNTER")
	codes := strings.Split(os.Getenv("FYRUN_TEST_CODES"), ",")
	raw, _ := os.ReadFile(counterFile)
	idx, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
	_ = os.WriteFile(counterFile, []byte(strconv.Itoa(idx+1)), 0o600)
	if idx >= len(codes) {
		os.Exit(0)
	}
	spec := strings.TrimSpace(codes[idx])
	if spec == "sleep" {
		time.Sleep(30 * time.Second)
		os.Exit(0)
	}
	code, err := strconv.Atoi(spec)
	if err != nil {
		os.Exit(2)
	}
	os.Exit(code)
}

type fakeManagedProcess struct {
	state           RuntimeState
	exitCode        int
	waitErr         error
	killErr         error
	keepBlockedKill bool
	blockCh         chan struct{}
	killed          atomic.Bool
	once            sync.Once
}

func (f *fakeManagedProcess) State() RuntimeState { return f.state }

func (f *fakeManagedProcess) Wait() (int, error) {
	if f.blockCh != nil {
		<-f.blockCh
	}
	return f.exitCode, f.waitErr
}

func (f *fakeManagedProcess) Kill() error {
	f.killed.Store(true)
	if f.killErr != nil {
		return f.killErr
	}
	if f.blockCh != nil && !f.keepBlockedKill {
		f.once.Do(func() { close(f.blockCh) })
	}
	return nil
}

func readStateJSON(t *testing.T, vmDir string) RuntimeState {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(vmDir, stateFileName))
	if err != nil {
		t.Fatalf("read state file: %v", err)
	}
	var st RuntimeState
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatalf("unmarshal state file: %v", err)
	}
	return st
}

func TestSuperviseRelaunchesSubprocessOnExitCode10AndCleansUp(t *testing.T) {
	vmDir := t.TempDir()
	counterFile := filepath.Join(vmDir, "attempt.txt")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	env := append(os.Environ(),
		"GO_WANT_FYRUN_SUPERVISOR_HELPER=1",
		"FYRUN_TEST_COUNTER="+counterFile,
		"FYRUN_TEST_CODES=10,10,0",
	)
	launcher := ExecLauncher{
		Executable: exe,
		Args:       []string{"-test.run=^TestSupervisorHelperProcess$"},
		Dir:        vmDir,
		Env:        env,
		LogPath:    filepath.Join(vmDir, "logs", "fyrun.log"),
	}
	var seenPIDs []int
	sup := &Supervisor{
		VMDir:            vmDir,
		MaxRapidRestarts: 4,
		RebootDelay:      5 * time.Millisecond,
		Launch:           launcher.Launch,
		OnStateChange: func(st RuntimeState, attempt int) {
			diskState := readStateJSON(t, vmDir)
			if diskState.PID != st.PID || st.PID <= 0 {
				t.Errorf("attempt %d: state file PID=%d, want %d", attempt, diskState.PID, st.PID)
			}
			seenPIDs = append(seenPIDs, st.PID)
		},
	}
	res, err := sup.Run(context.Background())
	if err != nil {
		t.Fatalf("Supervisor.Run: %v", err)
	}
	if res.Launches != 3 || res.Reboots != 2 || res.LastExitCode != ExitCodeClean {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(seenPIDs) != 3 {
		t.Fatalf("expected 3 state updates, got %v", seenPIDs)
	}
	if _, err := os.Stat(filepath.Join(vmDir, stateFileName)); !os.IsNotExist(err) {
		t.Fatalf("expected state file removed after clean exit, got %v", err)
	}
}

func TestForceIntentOnlyPreventsRebootOfMatchingProcess(t *testing.T) {
	for _, match := range []bool{true, false} {
		dir := t.TempDir()
		raw, err := json.Marshal(forceIntent{PID: 42, CreatedAt: 1})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, forceFile), raw, 0600); err != nil {
			t.Fatal(err)
		}
		want := 1
		if !match {
			want = 2
		}
		sup := Supervisor{VMDir: dir, Launch: func(_ context.Context, attempt int) (ManagedProcess, error) {
			if attempt > want {
				t.Fatal("unexpected relaunch")
			}
			p := &fakeManagedProcess{state: RuntimeState{PID: 42, CreatedAt: int64(want)}}
			if attempt == 1 {
				p.exitCode = ExitCodeReboot
			}
			return p, nil
		}}
		if result, err := sup.Run(t.Context()); err != nil || result.Launches != want {
			t.Fatalf("match=%t: %+v %v", match, result, err)
		}
	}
}

func TestSuperviseEnforcesMaxRapidRestartsAndResetsAfterWindow(t *testing.T) {
	t.Run("stops_at_max_rapid_restarts", func(t *testing.T) {
		vmDir := t.TempDir()
		baseTime := time.Unix(1700000000, 0)
		sup := &Supervisor{
			VMDir:              vmDir,
			MaxRapidRestarts:   2,
			RapidRestartWindow: 60 * time.Second,
			RebootDelay:        0,
			Now:                func() time.Time { return baseTime },
			Launch: func(_ context.Context, attempt int) (ManagedProcess, error) {
				return &fakeManagedProcess{
					state:    RuntimeState{PID: 1000 + attempt, CreatedAt: int64(attempt)},
					exitCode: ExitCodeReboot,
				}, nil
			},
		}
		res, err := sup.Run(context.Background())
		if err == nil || !strings.Contains(err.Error(), "max rapid reboot restarts") {
			t.Fatalf("expected max rapid restart error, got %v", err)
		}
		if res.Launches != 3 || res.Reboots != 2 {
			t.Fatalf("unexpected result: %+v", res)
		}
		if _, statErr := os.Stat(filepath.Join(vmDir, stateFileName)); !os.IsNotExist(statErr) {
			t.Fatalf("expected state file cleaned up on limit error, got %v", statErr)
		}
	})

	t.Run("resets_counter_after_long_uptime", func(t *testing.T) {
		vmDir := t.TempDir()
		clock := time.Unix(1700000000, 0)
		// Each run lasts 90s (> 60s window), so 3 reboots succeed even with MaxRapidRestarts=1.
		codes := []int{ExitCodeReboot, ExitCodeReboot, ExitCodeReboot, ExitCodeClean}
		sup := &Supervisor{
			VMDir:              vmDir,
			MaxRapidRestarts:   1,
			RapidRestartWindow: 60 * time.Second,
			RebootDelay:        0,
			Now:                func() time.Time { return clock },
			Launch: func(_ context.Context, attempt int) (ManagedProcess, error) {
				proc := &fakeManagedProcess{
					state:    RuntimeState{PID: 2000 + attempt, CreatedAt: int64(attempt)},
					exitCode: codes[attempt-1],
				}
				clock = clock.Add(90 * time.Second)
				return proc, nil
			},
		}
		res, err := sup.Run(context.Background())
		if err != nil {
			t.Fatalf("expected clean exit after spaced reboots, got %v", err)
		}
		if res.Launches != 4 || res.Reboots != 3 || res.LastExitCode != 0 {
			t.Fatalf("unexpected result: %+v", res)
		}
	})
}

func TestSuperviseCleansUpOnFatalExitCancelAndStateWriteFailure(t *testing.T) {
	t.Run("fatal_exit_cleans_state", func(t *testing.T) {
		vmDir := t.TempDir()
		sup := &Supervisor{
			VMDir: vmDir,
			Launch: func(_ context.Context, _ int) (ManagedProcess, error) {
				return &fakeManagedProcess{
					state:    RuntimeState{PID: 3001, CreatedAt: 1},
					exitCode: 1,
				}, nil
			},
		}
		res, err := sup.Run(context.Background())
		if err == nil || res.LastExitCode != 1 {
			t.Fatalf("expected fatal exit error with code 1, got (%+v, %v)", res, err)
		}
		if _, statErr := os.Stat(filepath.Join(vmDir, stateFileName)); !os.IsNotExist(statErr) {
			t.Fatalf("expected state file cleaned up on fatal exit, got %v", statErr)
		}
	})

	t.Run("context_cancel_kills_process_and_cleans_state", func(t *testing.T) {
		vmDir := t.TempDir()
		ctx, cancel := context.WithCancel(context.Background())
		proc := &fakeManagedProcess{
			state:    RuntimeState{PID: 3002, CreatedAt: 2},
			exitCode: 0,
			blockCh:  make(chan struct{}),
		}
		sup := &Supervisor{
			VMDir: vmDir,
			Launch: func(_ context.Context, _ int) (ManagedProcess, error) {
				return proc, nil
			},
			OnStateChange: func(_ RuntimeState, _ int) {
				cancel()
			},
		}
		_, err := sup.Run(ctx)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if !proc.killed.Load() {
			t.Fatal("expected running child process to be killed on context cancel")
		}
		if _, statErr := os.Stat(filepath.Join(vmDir, stateFileName)); !os.IsNotExist(statErr) {
			t.Fatalf("expected state file cleaned up on cancel, got %v", statErr)
		}
	})

	t.Run("state_write_failure_kills_orphan", func(t *testing.T) {
		vmDir := t.TempDir()
		writeErr := errors.New("write refused")
		proc := &fakeManagedProcess{
			state:   RuntimeState{PID: 3003, CreatedAt: 3},
			blockCh: make(chan struct{}),
		}
		sup := &Supervisor{
			VMDir:      vmDir,
			WriteState: func(string, any, os.FileMode) error { return writeErr },
			Launch: func(_ context.Context, _ int) (ManagedProcess, error) {
				return proc, nil
			},
		}
		_, err := sup.Run(context.Background())
		if !errors.Is(err, writeErr) {
			t.Fatalf("expected writeErr, got %v", err)
		}
		if !proc.killed.Load() {
			t.Fatal("expected child killed when state file write fails")
		}
	})
}

func TestSuperviseDoesNotHangWhenKillFailsOrWaitStalls(t *testing.T) {
	t.Run("kill_error_returns_promptly_without_hanging", func(t *testing.T) {
		vmDir := t.TempDir()
		ctx, cancel := context.WithCancel(context.Background())
		verifyErr := errors.New("cannot verify FyRun process identity")
		block := make(chan struct{})
		defer close(block)
		proc := &fakeManagedProcess{
			state:   RuntimeState{PID: 0x7ffffff0, CreatedAt: 100},
			killErr: verifyErr,
			blockCh: block,
		}
		sup := &Supervisor{
			VMDir:           vmDir,
			KillWaitTimeout: 100 * time.Millisecond,
			Launch: func(_ context.Context, _ int) (ManagedProcess, error) {
				return proc, nil
			},
			OnStateChange: func(_ RuntimeState, _ int) {
				cancel()
			},
		}
		done := make(chan error, 1)
		go func() {
			_, err := sup.Run(ctx)
			done <- err
		}()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) || !errors.Is(err, verifyErr) {
				t.Fatalf("err = %v, want context.Canceled joined with verifyErr", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Supervisor.Run hung after Kill returned verification error")
		}
	})

	t.Run("wait_timeout_bounds_cancel_after_kill", func(t *testing.T) {
		vmDir := t.TempDir()
		ctx, cancel := context.WithCancel(context.Background())
		block := make(chan struct{})
		defer close(block)
		proc := &fakeManagedProcess{
			state:           RuntimeState{PID: 0x7ffffff4, CreatedAt: 101},
			keepBlockedKill: true,
			blockCh:         block,
		}
		sup := &Supervisor{
			VMDir:           vmDir,
			KillWaitTimeout: 40 * time.Millisecond,
			Launch: func(_ context.Context, _ int) (ManagedProcess, error) {
				return proc, nil
			},
			OnStateChange: func(_ RuntimeState, _ int) {
				cancel()
			},
		}
		done := make(chan error, 1)
		go func() {
			_, err := sup.Run(ctx)
			done <- err
		}()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "timed out waiting") {
				t.Fatalf("err = %v, want context.Canceled with kill wait timeout", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Supervisor.Run hung when Wait stalled after Kill")
		}
	})

	t.Run("state_write_failure_with_kill_error_does_not_hang", func(t *testing.T) {
		vmDir := t.TempDir()
		writeErr := errors.New("disk full")
		killErr := errors.New("missing process creation time")
		block := make(chan struct{})
		defer close(block)
		proc := &fakeManagedProcess{
			state:   RuntimeState{PID: 0x7ffffff8, CreatedAt: 0},
			killErr: killErr,
			blockCh: block,
		}
		sup := &Supervisor{
			VMDir:           vmDir,
			KillWaitTimeout: 40 * time.Millisecond,
			WriteState:      func(string, any, os.FileMode) error { return writeErr },
			Launch: func(_ context.Context, _ int) (ManagedProcess, error) {
				return proc, nil
			},
		}
		done := make(chan error, 1)
		go func() {
			_, err := sup.Run(context.Background())
			done <- err
		}()
		select {
		case err := <-done:
			if !errors.Is(err, writeErr) || !errors.Is(err, killErr) {
				t.Fatalf("err = %v, want writeErr joined with killErr", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Supervisor.Run hung in persistStateOrKill after Kill error")
		}
	})
}

func TestExecLauncherFailsAndKillsChildWhenCreateTimeUnavailable(t *testing.T) {
	vmDir := t.TempDir()
	counterFile := filepath.Join(vmDir, "attempt.txt")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	launcher := ExecLauncher{
		Executable:      exe,
		Args:            []string{"-test.run=^TestSupervisorHelperProcess$"},
		Dir:             vmDir,
		Env:             append(os.Environ(), "GO_WANT_FYRUN_SUPERVISOR_HELPER=1", "FYRUN_TEST_COUNTER="+counterFile, "FYRUN_TEST_CODES=sleep"),
		LogPath:         filepath.Join(vmDir, "logs", "fyrun.log"),
		KillWaitTimeout: 2 * time.Second,
		processCreateTime: func(uint32) (int64, bool) {
			return 0, false
		},
	}
	start := time.Now()
	proc, err := launcher.Launch(context.Background(), 1)
	if err == nil || !strings.Contains(err.Error(), "process creation time") {
		if proc != nil {
			_ = proc.Kill()
		}
		t.Fatalf("Launch = (%v, %v), want creation time error", proc, err)
	}
	if elapsed := time.Since(start); elapsed >= 5*time.Second {
		t.Fatalf("Launch took %s; child handle was not killed immediately", elapsed)
	}
}
