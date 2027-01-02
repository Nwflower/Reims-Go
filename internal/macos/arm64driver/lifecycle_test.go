package arm64driver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/filelock"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
)

func TestDesktopCloseEnv(t *testing.T) {
	d := &Driver{}
	for _, tt := range []struct{ desktop, headless bool }{{false, false}, {true, true}, {true, false}} {
		d.desktop = tt.desktop
		opts := d.buildLaunchOptions("dir", Profile{Name: "mac"}, tt.headless, "", nil)
		env := strings.Join(opts.Env, "\n")
		want := tt.desktop && !tt.headless
		if strings.Contains(env, "REIMS_GO_VM_CLOSE_NAME="+driver.NewVMRef(d.ID(), "mac").Key()) != want || strings.Contains(env, "REIMS_GO_VM_CLOSE_EXE=") != want {
			t.Fatalf("%+v got %v", tt, opts.Env)
		}
	}
}

type fakeManagedProc struct {
	state  fyrun.RuntimeState
	done   chan struct{}
	waited atomic.Bool
	killed atomic.Bool
	onKill func()
}

func newFakeManagedProc() *fakeManagedProc {
	return &fakeManagedProc{done: make(chan struct{})}
}

func (p *fakeManagedProc) State() fyrun.RuntimeState { return p.state }

func (p *fakeManagedProc) Wait() (int, error) {
	<-p.done
	p.waited.Store(true)
	return 0, nil
}

func (p *fakeManagedProc) Kill() error {
	p.killed.Store(true)
	if p.onKill != nil {
		p.onKill()
	}
	return nil
}

func (p *fakeManagedProc) finish() {
	select {
	case <-p.done:
	default:
		close(p.done)
	}
}

func TestRequestGracefulShutdownOnlyMapsTimeoutError(t *testing.T) {
	dir := t.TempDir()
	running := func(string) bool { return true }

	// 1. Timeout from fyrun.StopVM maps to driver.ErrGracefulShutdownTimeout.
	timeoutErr := requestGracefulShutdown(t.Context(), dir, time.Second, running, func(context.Context, string, bool, time.Duration) error {
		return fmt.Errorf("%w %s", fyrun.ErrShutdownTimeout, time.Second)
	})
	if !errors.Is(timeoutErr, driver.ErrGracefulShutdownTimeout) {
		t.Fatalf("timeout error = %v, want ErrGracefulShutdownTimeout", timeoutErr)
	}

	// 2. Context cancellation must NOT be disguised as ErrGracefulShutdownTimeout.
	cancelErr := requestGracefulShutdown(t.Context(), dir, time.Second, running, func(context.Context, string, bool, time.Duration) error {
		return context.Canceled
	})
	if !errors.Is(cancelErr, context.Canceled) || errors.Is(cancelErr, driver.ErrGracefulShutdownTimeout) {
		t.Fatalf("cancel error = %v, want context.Canceled without ErrGracefulShutdownTimeout", cancelErr)
	}

	// 3. Unverified process error must NOT be disguised as ErrGracefulShutdownTimeout.
	unverified := errors.New("refusing to stop an unverified FyRun process")
	gotErr := requestGracefulShutdown(t.Context(), dir, time.Second, running, func(context.Context, string, bool, time.Duration) error {
		return unverified
	})
	if !errors.Is(gotErr, unverified) || errors.Is(gotErr, driver.ErrGracefulShutdownTimeout) {
		t.Fatalf("unverified error = %v, want original error without ErrGracefulShutdownTimeout", gotErr)
	}
}

func TestFinishArm64ResumePreservesSnapshotUntilGuestRunning(t *testing.T) {
	t.Run("early exit preserves suspend snapshot", func(t *testing.T) {
		proc := newFakeManagedProc()
		proc.onKill = proc.finish
		discarded := false
		err := finishArm64Resume(
			t.Context(),
			proc,
			func(context.Context) (fyrun.ConsoleStatus, error) {
				return fyrun.ConsoleStatus{State: "loading"}, nil
			},
			func() bool { return false },
			func() error { discarded = true; return nil },
			io.Discard,
		)
		if err == nil {
			t.Fatal("expected error when process exits before running")
		}
		if discarded {
			t.Fatal("suspend snapshot was discarded despite early exit")
		}
		if !proc.waited.Load() {
			t.Fatal("expected failed resume process to be reaped")
		}
	})

	t.Run("canceled context before running preserves suspend snapshot", func(t *testing.T) {
		proc := newFakeManagedProc()
		proc.onKill = proc.finish
		ctx, cancel := context.WithCancel(t.Context())
		calls := 0
		discarded := false
		err := finishArm64Resume(
			ctx,
			proc,
			func(context.Context) (fyrun.ConsoleStatus, error) {
				calls++
				if calls == 1 {
					cancel()
				}
				return fyrun.ConsoleStatus{State: "restoring"}, nil
			},
			func() bool { return true },
			func() error { discarded = true; return nil },
			io.Discard,
		)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if discarded {
			t.Fatal("suspend snapshot was discarded after canceled resume")
		}
	})

	t.Run("discards snapshot only after status reports running", func(t *testing.T) {
		proc := newFakeManagedProc()
		defer proc.finish()
		polls := 0
		discarded := 0
		err := finishArm64Resume(
			t.Context(),
			proc,
			func(context.Context) (fyrun.ConsoleStatus, error) {
				polls++
				if polls < 2 {
					return fyrun.ConsoleStatus{State: "restoring"}, nil
				}
				return fyrun.ConsoleStatus{State: "running"}, nil
			},
			func() bool { return true },
			func() error { discarded++; return nil },
			io.Discard,
		)
		if err != nil {
			t.Fatalf("finishArm64Resume: %v", err)
		}
		if discarded != 1 || polls != 2 {
			t.Fatalf("discarded=%d polls=%d, want 1 and 2", discarded, polls)
		}
	})
}

func TestWaitHeadlessEACSProcessWaitsForExitOnTimeoutAndCancel(t *testing.T) {
	t.Run("timeout waits for process exit", func(t *testing.T) {
		proc := newFakeManagedProc()
		err := waitHeadlessEACSProcess(t.Context(), proc, t.TempDir(), 10*time.Millisecond, 25*time.Millisecond, func() error {
			go func() {
				time.Sleep(40 * time.Millisecond)
				proc.finish()
			}()
			return nil
		})
		if err != nil {
			t.Fatalf("waitHeadlessEACSProcess(timeout): %v", err)
		}
		if !proc.waited.Load() {
			t.Fatal("returned from timeout branch before child process finished exiting")
		}
	})

	t.Run("cancel waits for process exit", func(t *testing.T) {
		proc := newFakeManagedProc()
		ctx, cancel := context.WithCancel(t.Context())
		go func() {
			time.Sleep(20 * time.Millisecond)
			cancel()
		}()
		err := waitHeadlessEACSProcess(ctx, proc, t.TempDir(), 10*time.Millisecond, 5*time.Second, func() error {
			go func() {
				time.Sleep(40 * time.Millisecond)
				proc.finish()
			}()
			return nil
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("waitHeadlessEACSProcess(cancel) = %v, want context.Canceled", err)
		}
		if !proc.waited.Load() {
			t.Fatal("returned from cancel branch before child process finished exiting")
		}
	})
}

func TestEraserCrashScannerIncrementalAndReset(t *testing.T) {
	dir := t.TempDir()
	serialPath := filepath.Join(dir, "fyrun-serial.log")
	scanner := eraserCrashScanner{path: serialPath}

	if scanner.Check() {
		t.Fatal("unexpected crash on absent file")
	}
	// Chunk 1: contains com.apple.eacs only.
	if err := os.WriteFile(serialPath, []byte("booting com.apple.eacs service\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if scanner.Check() {
		t.Fatal("unexpected crash before crash signal appears")
	}
	// Unchanged file: no false trigger.
	if scanner.Check() {
		t.Fatal("unexpected crash on unchanged file")
	}
	// Chunk 2: append EXC_CRASH later in the same attempt.
	f, err := os.OpenFile(serialPath, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("process terminated with EXC_CRASH\n")
	_ = f.Close()
	if !scanner.Check() {
		t.Fatal("expected incremental scanner to detect crash across chunks")
	}
}

func TestRunHeadlessEACSAttemptClearsStaleCrashLogBeforeRetry(t *testing.T) {
	dir := t.TempDir()
	p := Profile{Name: "arm-eacs", CPUs: 4, MemoryMiB: 4096, ECID: "0x1"}
	if err := writeProfile(dir, p); err != nil {
		t.Fatal(err)
	}
	serialPath := filepath.Join(dir, "logs", "fyrun-serial.log")
	if err := os.MkdirAll(filepath.Dir(serialPath), 0o700); err != nil {
		t.Fatal(err)
	}
	// Leave a stale crash signature from a prior attempt on disk.
	if err := os.WriteFile(serialPath, []byte("AppleKeyStore: eraser crashed\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	drv := &Driver{}
	killed := atomic.Bool{}
	polls := atomic.Int32{}
	wait, err := drv.launchHeadlessLocked(t.Context(), dir, p, 2, 5*time.Millisecond, time.Second, driver.SuperviseOptions{
		StartNext: func(context.Context) error {
			// New attempt does not overwrite fyrun-serial.log immediately.
			return nil
		},
		LivePID: func(string) (int, error) {
			if polls.Add(1) < 3 {
				return 0x7ffffff0, nil
			}
			return 0, nil
		},
		KillProcess: func(string) error {
			killed.Store(true)
			return nil
		},
	})
	if err == nil {
		err = wait()
	}
	if err != nil {
		t.Fatalf("headless attempt: %v", err)
	}
	if killed.Load() {
		t.Fatal("stale crash log from prior attempt falsely killed retry attempt")
	}
}

func TestEraserCrashScannerMatchesMarkersInEitherOrder(t *testing.T) {
	for _, parts := range [][2]string{
		{"com.apple.eacs", "EXC_CRASH"},
		{"Service exited due to SIGABRT", "com.apple.eacs"},
	} {
		path := filepath.Join(t.TempDir(), "serial.log")
		s := eraserCrashScanner{path: path}
		text := parts[0] + strings.Repeat(" ", 512)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if s.Check() {
			t.Fatalf("%q alone reported a crash", parts[0])
		}
		if err := os.WriteFile(path, []byte(text+parts[1]), 0o600); err != nil {
			t.Fatal(err)
		}
		if !s.Check() {
			t.Fatalf("missed %q followed by %q", parts[0], parts[1])
		}
	}
}

func TestStopLeavesRoomForForceStop(t *testing.T) {
	cfg := config.Config{DataRoot: t.TempDir()}
	drv := New(func() config.Config { return cfg }, driver.ConsoleFrameImages{})
	dir, err := drv.vmDir("stopping")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeProfile(dir, Profile{Name: "stopping", CPUs: 4, MemoryMiB: 8192, Disk: "disk.img", Firmware: "fw.bin", Aux: "aux.img", InstallState: &InstallState{NeedsEACS: true}}); err != nil {
		t.Fatal(err)
	}
	userStopped := func() bool {
		p, err := readProfile(dir)
		if err != nil {
			t.Fatal(err)
		}
		return p.InstallState.UserStopped
	}
	running := true
	isRunning := func(string) bool { return running }
	timeout := errors.New("still shutting down")

	// The guest ignores the request and nobody forces it off.
	if err := drv.stopWith(t.Context(), dir, isRunning, func() error { return timeout }); !errors.Is(err, timeout) {
		t.Fatalf("stop = %v", err)
	}
	if userStopped() {
		t.Fatal("a VM that kept running is recorded as stopped")
	}

	// A forced stop gets through while the graceful one is still waiting.
	err = drv.stopWith(t.Context(), dir, isRunning, func() error {
		short, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := drv.stopWith(short, dir, isRunning, func() error { running = false; return nil }); err != nil {
			t.Errorf("forced stop: %v", err)
		}
		return timeout
	})
	if !errors.Is(err, timeout) {
		t.Fatalf("stop = %v", err)
	}
	if !userStopped() {
		t.Fatal("the forced stop was forgotten")
	}
}

func TestDeleteRetriesLeftoverTrash(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "vm")
	stale := filepath.Join(root, trashPrefix+"old-0123456789ab")
	other := filepath.Join(root, "keep")
	for _, d := range []string{dir, stale, other} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "disk.img"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := removeLockedVMDir(dir); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "keep" {
		t.Fatalf("left behind: %v", entries)
	}
}

func TestDeleteExternalLockAndAtomicRetry(t *testing.T) {
	dataRoot := t.TempDir()
	cfg := config.Config{DataRoot: dataRoot}
	drv := New(func() config.Config { return cfg }, driver.ConsoleFrameImages{})

	vmName := "del-retry"
	dir, err := drv.vmDir(vmName)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeProfile(dir, Profile{Name: vmName, CPUs: 4, MemoryMiB: 8192, Disk: "disk.img", Firmware: "fw.bin", Aux: "aux.img"}); err != nil {
		t.Fatal(err)
	}
	if err := driver.WriteOwnerDriver(dir, DriverID); err != nil {
		t.Fatal(err)
	}
	diskPath := filepath.Join(dir, "disk.img")
	f, err := os.OpenFile(diskPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	// Lock path must live outside dir so Delete can hold it across rename/remove.
	lockPath := vmLockPath(dir)
	if rel, err := filepath.Rel(dir, lockPath); err == nil && filepath.IsLocal(rel) {
		t.Fatalf("lock path %q must be outside VM dir %q", lockPath, dir)
	}

	// While an exclusive external lock is held, Delete must block/fail without touching dir.
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	unlock, err := filelock.AcquireTimeout(t.Context(), lockPath, time.Second, 10*time.Millisecond)
	if err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	shortCtx, cancel := context.WithTimeout(t.Context(), 120*time.Millisecond)
	delErr := drv.Delete(shortCtx, vmName, false, nil, nil)
	cancel()
	unlock()
	if delErr == nil {
		_ = f.Close()
		t.Fatal("Delete succeeded while external VM lock was held")
	}
	if driver.ReadOwnerDriver(dir) != DriverID {
		_ = f.Close()
		t.Fatalf("Delete modified owner marker while lock was held")
	}

	// On Windows, holding an open file handle inside dir forces os.Rename to fail
	// atomically before deleting any files, leaving the VM intact and retryable.
	if err := drv.Delete(t.Context(), vmName, false, nil, nil); err == nil {
		_ = f.Close()
		t.Skip("OS permits renaming a directory with an open file handle inside it")
	}
	if driver.ReadOwnerDriver(dir) != DriverID {
		_ = f.Close()
		t.Fatalf("failed Delete removed owner marker; VM is no longer retryable")
	}
	if _, err := os.Stat(filepath.Join(dir, profileName)); err != nil {
		_ = f.Close()
		t.Fatalf("failed Delete removed %s: %v", profileName, err)
	}

	// Closing the handle makes retry succeed cleanly and leaves no trash dirs behind.
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := drv.Delete(t.Context(), vmName, false, nil, nil); err != nil {
		t.Fatalf("Delete retry failed: %v", err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("VM dir still exists after Delete retry: %v", err)
	}
	entries, err := os.ReadDir(filepath.Dir(dir))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".deleting-") {
			t.Fatalf("leftover staging directory after Delete: %s", e.Name())
		}
	}
}

func TestDeleteCancelsSupervisorAndWaits(t *testing.T) {
	dataRoot := t.TempDir()
	cfg := config.Config{DataRoot: dataRoot}
	drv := New(func() config.Config { return cfg }, driver.ConsoleFrameImages{})

	vmName := "del-sup"
	dir, err := drv.vmDir(vmName)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeProfile(dir, Profile{Name: vmName, CPUs: 4, MemoryMiB: 8192, Disk: "disk.img", Firmware: "fw.bin", Aux: "aux.img"}); err != nil {
		t.Fatal(err)
	}
	if err := driver.WriteOwnerDriver(dir, DriverID); err != nil {
		t.Fatal(err)
	}

	supCtx, h := drv.registerSupervisor(dir)
	var exited atomic.Bool
	go func() {
		<-supCtx.Done()
		time.Sleep(40 * time.Millisecond)
		exited.Store(true)
		drv.finishSupervisor(dir, h)
	}()

	if err := drv.Delete(t.Context(), vmName, false, nil, nil); err != nil {
		t.Fatalf("Delete with active supervisor failed: %v", err)
	}
	if !exited.Load() {
		t.Fatal("Delete returned before background supervisor finished exiting")
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("VM dir still exists after Delete: %v", err)
	}
}

func TestSupervisorMarksStoppingAndAbortsRelaunch(t *testing.T) {
	drv := New(func() config.Config { return config.Config{DataRoot: t.TempDir()} }, driver.ConsoleFrameImages{})
	dir := t.TempDir()
	ctx, h := drv.registerSupervisor(dir)
	defer drv.finishSupervisor(dir, h)

	finish := drv.markSupervisorStopping(dir)
	if !h.stopRequested.Load() {
		t.Fatal("expected stopRequested=true while stopping")
	}
	if ctx.Err() != nil {
		t.Fatal("markSupervisorStopping must not kill the live VM before graceful stop completes")
	}
	finish(false)
	if h.stopRequested.Load() || ctx.Err() != nil {
		t.Fatal("failed stop should clear stopRequested without cancelling supervisor")
	}
	finish = drv.markSupervisorStopping(dir)
	finish(true)
	if ctx.Err() == nil {
		t.Fatal("successful stop should cancel supervisor")
	}
}
