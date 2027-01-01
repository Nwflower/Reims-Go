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
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

type supervisorHandle struct {
	cancel        context.CancelFunc
	done          chan struct{}
	stopRequested atomic.Bool
}

func supervisorKey(dir string) string {
	return strings.ToLower(filepath.Clean(dir))
}

func (d *Driver) registerSupervisor(dir string) (context.Context, *supervisorHandle) {
	key := supervisorKey(dir)
	ctx, cancel := context.WithCancel(context.Background())
	h := &supervisorHandle{cancel: cancel, done: make(chan struct{})}
	d.supMu.Lock()
	if d.supervisors == nil {
		d.supervisors = make(map[string]*supervisorHandle)
	}
	d.supervisors[key] = h
	d.supMu.Unlock()
	return ctx, h
}

func (d *Driver) finishSupervisor(dir string, h *supervisorHandle) {
	key := supervisorKey(dir)
	d.supMu.Lock()
	if d.supervisors != nil && d.supervisors[key] == h {
		delete(d.supervisors, key)
	}
	d.supMu.Unlock()
	h.cancel()
	close(h.done)
}

func (d *Driver) stopSupervisor(ctx context.Context, dir string) error {
	key := supervisorKey(dir)
	d.supMu.Lock()
	h := d.supervisors[key]
	d.supMu.Unlock()
	if h == nil {
		return nil
	}
	h.stopRequested.Store(true)
	h.cancel()
	if ctx == nil {
		<-h.done
		return nil
	}
	select {
	case <-h.done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("waiting for ARM64 supervisor to stop: %w", ctx.Err())
	}
}

func (d *Driver) markSupervisorStopping(dir string) func(stopped bool) {
	key := supervisorKey(dir)
	d.supMu.Lock()
	h := d.supervisors[key]
	d.supMu.Unlock()
	if h == nil {
		return func(bool) {}
	}
	h.stopRequested.Store(true)
	return func(stopped bool) {
		if stopped {
			h.cancel()
		} else {
			h.stopRequested.Store(false)
		}
	}
}

func (d *Driver) buildLaunchOptions(dir string, p Profile, headless bool, loadState string, extraEnv []string) fyrun.Arm64LaunchOptions {
	if d.desktop && !headless {
		extraEnv = append(extraEnv, vmstart.CloseRequestEnv(driver.NewVMRef(d.ID(), p.Name).Key())...)
	}
	return fyrun.Arm64LaunchOptions{
		Name:          p.Name,
		VMDir:         dir,
		Resolution:    p.Resolution,
		Network:       p.Network,
		MACAddress:    p.MACAddress,
		SSHPort:       p.SSHPort,
		Audio:         p.Audio,
		Headless:      headless,
		Borderless:    p.Borderless,
		WindowTitle:   p.Name,
		LoadStatePath: loadState,
		Env:           extraEnv,
	}
}

func (d *Driver) startManaged(ctx context.Context, name string, headless bool, extraEnv []string, stdout io.Writer) (driver.StartResult, error) {
	dir, err := d.vmDir(name)
	if err != nil {
		return driver.StartResult{}, err
	}
	unlock, err := d.lockVM(ctx, dir)
	if err != nil {
		return driver.StartResult{}, err
	}
	defer unlock()

	mgr := d.manager()
	original, automatic := ctx.Value(continuationKey{}).(os.FileInfo)
	if automatic && !sameVM(dir, original) {
		return driver.StartResult{}, context.Canceled
	}
	if automatic && mgr.IsRunning(dir) {
		return driver.StartResult{}, nil
	}
	p, err := d.prepareBootLocked(ctx, dir, automatic)
	if err != nil {
		saveInstallErrorLocked(dir, err)
		return driver.StartResult{}, err
	}
	if !automatic {
		original, err = os.Stat(dir)
		if err != nil {
			return driver.StartResult{}, err
		}
	}
	resumePath, err := mgr.ResumeStatePath(dir)
	if err != nil {
		return driver.StartResult{}, err
	}
	media := p.media(dir)
	opts := d.buildLaunchOptions(dir, p, headless, resumePath, extraEnv)
	proc, err := mgr.LaunchArm64VM(ctx, opts, media, 1)
	if err != nil {
		saveInstallErrorLocked(dir, err)
		return driver.StartResult{}, err
	}
	st := proc.State()
	if resumePath != "" {
		if err := finishArm64Resume(ctx, proc,
			func(c context.Context) (fyrun.ConsoleStatus, error) {
				return fyrun.ConsoleClient{Endpoint: st.Endpoint}.Status(c)
			},
			func() bool { return mgr.IsRunning(dir) },
			func() error { return mgr.DiscardSuspendState(dir) },
			stdout,
		); err != nil {
			_ = mgr.StopVM(context.Background(), dir, true, 5*time.Second)
			return driver.StartResult{}, err
		}
	}
	if stdout != nil {
		_, _ = fmt.Fprintf(stdout, "Started %s under FyRun ARM64 (PID %d)\n", name, st.PID)
	}

	// Supervise guest reboots (exit code 10) in the background without holding
	// the Start request open.
	if err := d.stopSupervisor(ctx, dir); err != nil {
		_ = mgr.StopVM(context.Background(), dir, true, 5*time.Second)
		return driver.StartResult{}, err
	}
	supCtx, supHandle := d.registerSupervisor(dir)
	go d.supervise(supCtx, supHandle, dir, original, headless, extraEnv, proc)
	return driver.StartResult{}, nil
}

// finishArm64Resume confirms the resumed guest has reached running state before
// discarding its suspend snapshot. If the process exits early or times out,
// the process is terminated and the suspend snapshot is preserved for retry.
func finishArm64Resume(
	ctx context.Context,
	proc fyrun.ManagedProcess,
	statusFn func(context.Context) (fyrun.ConsoleStatus, error),
	isAlive func() bool,
	discard func() error,
	stdout io.Writer,
) error {
	const resumeConfirmTimeout = 20 * time.Second
	if err := confirmArm64Running(ctx, resumeConfirmTimeout, 100*time.Millisecond, statusFn, isAlive); err != nil {
		_ = proc.Kill()
		_, _ = proc.Wait()
		return err
	}
	if err := discard(); err != nil && stdout != nil {
		_, _ = fmt.Fprintf(stdout, "Warning: could not remove consumed FyRun suspend state: %v\n", err)
	}
	return nil
}

func confirmArm64Running(
	ctx context.Context,
	timeout, poll time.Duration,
	statusFn func(context.Context) (fyrun.ConsoleStatus, error),
	isAlive func() bool,
) error {
	deadline := time.Now().Add(timeout)
	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("resume interrupted before guest confirmed running: %w", err)
		}
		if !isAlive() {
			return errors.New("FyRun ARM64 exited before guest resumed running; suspend snapshot preserved")
		}
		status, err := statusFn(ctx)
		if err == nil && strings.EqualFold(strings.TrimSpace(status.State), "running") {
			return nil
		}
		if !time.Now().Before(deadline) {
			if err != nil {
				return fmt.Errorf("FyRun ARM64 did not confirm running state after resume (%w); suspend snapshot preserved", err)
			}
			return fmt.Errorf("FyRun ARM64 stayed in state %q after resume; suspend snapshot preserved", status.State)
		}
		timer := time.NewTimer(poll)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("resume interrupted before guest confirmed running: %w", ctx.Err())
		case <-timer.C:
		}
	}
}

func (d *Driver) supervise(supCtx context.Context, h *supervisorHandle, dir string, original os.FileInfo, headless bool, extraEnv []string, first fyrun.ManagedProcess) {
	defer d.finishSupervisor(dir, h)
	mgr := d.manager()
	sup := fyrun.Supervisor{
		VMDir:       dir,
		LockCleanup: d.lockVM,
		// LaunchArm64VM already published fyrun.state.json before the control
		// handshake. Validate ownership instead of rewriting and risking a
		// kill after a successful resume.
		WriteState: func(_ string, value any, _ os.FileMode) error {
			st, live := mgr.InspectRunning(dir)
			if !live || st != value {
				return errors.New("FyRun process changed before supervision")
			}
			return nil
		},
		Launch: func(ctx context.Context, attempt int) (fyrun.ManagedProcess, error) {
			if attempt == 1 && first != nil {
				proc := first
				first = nil
				return proc, nil
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if h.stopRequested.Load() {
				return nil, context.Canceled
			}
			unlock, err := d.lockVM(ctx, dir)
			if err != nil {
				return nil, err
			}
			defer unlock()
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if h.stopRequested.Load() {
				return nil, context.Canceled
			}
			if !sameVM(dir, original) {
				return nil, errors.New("ARM64 VM is no longer owned; aborting supervisor reboot")
			}
			p, err := d.prepareBootLocked(ctx, dir, true)
			if err != nil {
				saveInstallErrorLocked(dir, err)
				return nil, err
			}
			if d.waitRebootMemory != nil {
				d.waitRebootMemory(ctx, p.MemoryMiB)
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			opts := d.buildLaunchOptions(dir, p, headless, "", extraEnv)
			proc, err := mgr.LaunchArm64VM(ctx, opts, p.media(dir), attempt)
			saveInstallErrorLocked(dir, err)
			return proc, err
		},
	}
	_, _ = sup.Run(supCtx)
}

func (d *Driver) Start(ctx context.Context, req driver.StartRequest) (driver.StartResult, error) {
	return d.startManaged(ctx, req.Ref.Name, vmstart.Headless(ctx), nil, req.Stdout)
}

func (d *Driver) Stop(ctx context.Context, name string, force bool, _, _ io.Writer) error {
	return d.stopManaged(ctx, name, force, false, 90*time.Second)
}

func (d *Driver) RequestGracefulShutdown(ctx context.Context, name string, waitTimeout time.Duration) error {
	return d.stopManaged(ctx, name, false, true, waitTimeout)
}

func (d *Driver) stopManaged(ctx context.Context, name string, force, graceful bool, timeout time.Duration) error {
	dir, err := d.vmDir(name)
	if err != nil {
		return err
	}
	mgr := d.manager()
	return d.stopWith(ctx, dir, mgr.IsRunning, func() error {
		if graceful {
			return requestGracefulShutdown(ctx, dir, timeout, mgr.IsRunning, mgr.StopVM)
		}
		return mgr.StopVM(ctx, dir, force, timeout)
	})
}

// stopWith records the stop under the VM lock but waits for the guest without
// it: a graceful shutdown can take 90 seconds, and the user must be able to
// force the VM off meanwhile. The recorded stop keeps automatic restarts away.
func (d *Driver) stopWith(ctx context.Context, dir string, isRunning func(string) bool, stop func() error) error {
	done, err := d.recordStop(ctx, dir)
	if err != nil {
		return err
	}
	err = stop()
	if errors.Is(context.Cause(ctx), driver.ErrStopSuperseded) {
		return driver.ErrStopSuperseded
	}
	// Another request may have stopped the VM while this one gave up waiting.
	stopped := err == nil || errors.Is(err, driver.ErrVMNotRunning) || !isRunning(dir)
	done(stopped)
	if !stopped {
		err = errors.Join(err, d.setUserStopped(context.WithoutCancel(ctx), dir, false))
	}
	return err
}

func (d *Driver) recordStop(ctx context.Context, dir string) (func(stopped bool), error) {
	if err := d.setUserStopped(ctx, dir, true); err != nil {
		return nil, err
	}
	return d.markSupervisorStopping(dir), nil
}

// setUserStopped is a no-op for a VM that has finished installing.
func (d *Driver) setUserStopped(ctx context.Context, dir string, stopped bool) error {
	unlock, err := d.lockVM(ctx, dir)
	if err != nil {
		return err
	}
	defer unlock()
	p, err := readProfile(dir)
	if err != nil || p.InstallState == nil {
		return nil
	}
	p.InstallState.UserStopped = stopped
	return writeProfile(dir, p)
}

func requestGracefulShutdown(
	ctx context.Context,
	dir string,
	waitTimeout time.Duration,
	isRunning func(string) bool,
	stopVM func(context.Context, string, bool, time.Duration) error,
) error {
	if !isRunning(dir) {
		return driver.ErrVMNotRunning
	}
	if waitTimeout <= 0 {
		waitTimeout = 90 * time.Second
	}
	if err := stopVM(ctx, dir, false, waitTimeout); err != nil {
		if errors.Is(err, fyrun.ErrShutdownTimeout) {
			return fmt.Errorf("%w: %w", driver.ErrGracefulShutdownTimeout, err)
		}
		return err
	}
	return nil
}

func (d *Driver) ForceStop(ctx context.Context, name string, _ uint64) error {
	return d.stopManaged(ctx, name, true, false, 5*time.Second)
}

func (d *Driver) Suspend(context.Context, driver.SuspendRequest) (driver.SuspendResult, error) {
	// The Monitor engine has disk snapshots but no persistent machine snapshots.
	return driver.SuspendResult{}, i18n.NewCodedError(i18n.EffectiveLocale(d.getConfig().Locale), "E_FYRUN_SUSPEND_UNSUPPORTED", "runtime.fyrun_suspend_unsupported", nil, nil)
}

func (d *Driver) Resume(ctx context.Context, req driver.ResumeRequest) (driver.StartResult, error) {
	dir, err := d.vmDir(req.Ref.Name)
	if err != nil {
		return driver.StartResult{}, err
	}
	info, err := d.manager().InspectSuspendState(dir)
	if err != nil {
		return driver.StartResult{}, err
	}
	if info == nil {
		return driver.StartResult{}, errors.New("no FyRun ARM64 suspend snapshot found")
	}
	headless := info.Headless || vmstart.Headless(ctx)
	return d.startManaged(ctx, req.Ref.Name, headless, req.ExtraEnv, req.Stdout)
}

func (d *Driver) DiscardSuspend(ctx context.Context, name string) error {
	dir, err := d.vmDir(name)
	if err != nil {
		return err
	}
	unlock, err := d.lockVM(ctx, dir)
	if err != nil {
		return err
	}
	defer unlock()
	if err := d.manager().CheckStopped(dir); err != nil {
		return err
	}
	return d.manager().DiscardSuspendState(dir)
}

func (d *Driver) InvokeAction(ctx context.Context, vmName, action string, params map[string]any) (any, error) {
	dir, err := d.vmDir(vmName)
	if err != nil {
		return nil, err
	}
	unlock, err := d.lockVM(ctx, dir)
	if err != nil {
		return nil, err
	}
	defer unlock()
	p, err := readProfile(dir)
	if err != nil {
		return nil, err
	}
	exe, _, err := d.manager().ResolveArm64Executable()
	if err != nil {
		return nil, err
	}
	img := fyrun.ImgClient{Exe: exe}
	disk := resolveLocalOrAbs(dir, p.Disk)
	snapName, _ := params["name"].(string)

	switch action {
	case "snapshot.list":
		return img.ListSnapshots(ctx, disk)
	case "snapshot.create":
		if err := d.manager().CheckStopped(dir); err != nil {
			return nil, err
		}
		return nil, img.RunSnapshot(ctx, "create", snapName, disk)
	case "snapshot.apply", "snapshot.restore":
		if err := d.manager().CheckStopped(dir); err != nil {
			return nil, err
		}
		return nil, img.RunSnapshot(ctx, "restore", snapName, disk)
	case "snapshot.delete":
		if err := d.manager().CheckStopped(dir); err != nil {
			return nil, err
		}
		return nil, img.RunSnapshot(ctx, "delete", snapName, disk)
	default:
		return nil, fmt.Errorf("unknown FyRun ARM64 action %q", action)
	}
}
