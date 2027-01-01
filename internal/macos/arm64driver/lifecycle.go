package arm64driver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

func (d *Driver) buildLaunchOptions(dir string, p Profile, headless bool, loadState string, extraEnv []string) fyrun.Arm64LaunchOptions {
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
	if err := mgr.CheckStopped(dir); err != nil {
		return driver.StartResult{}, err
	}
	p, err := readProfile(dir)
	if err != nil {
		return driver.StartResult{}, err
	}
	if err := d.finishEACSBeforeStart(ctx, dir, &p); err != nil {
		return driver.StartResult{}, err
	}
	resumePath, err := mgr.ResumeStatePath(dir)
	if err != nil {
		return driver.StartResult{}, err
	}
	media := p.media(dir)
	opts := d.buildLaunchOptions(dir, p, headless, resumePath, extraEnv)
	proc, err := mgr.LaunchArm64VM(ctx, opts, media, 1)
	if err != nil {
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
	go d.supervise(dir, p, headless, extraEnv, proc)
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

func (d *Driver) supervise(dir string, p Profile, headless bool, extraEnv []string, first fyrun.ManagedProcess) {
	mgr := d.manager()
	media := p.media(dir)
	sup := fyrun.Supervisor{
		VMDir: dir,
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
			opts := d.buildLaunchOptions(dir, p, headless, "", extraEnv)
			return mgr.LaunchArm64VM(ctx, opts, media, attempt)
		},
	}
	_, _ = sup.Run(context.Background())
}

func (d *Driver) Start(ctx context.Context, req driver.StartRequest) (driver.StartResult, error) {
	return d.startManaged(ctx, req.Ref.Name, vmstart.Headless(ctx), nil, req.Stdout)
}

func (d *Driver) Stop(ctx context.Context, name string, force bool, _, _ io.Writer) error {
	dir, err := d.vmDir(name)
	if err != nil {
		return err
	}
	return d.manager().StopVM(ctx, dir, force, 90*time.Second)
}

func (d *Driver) RequestGracefulShutdown(ctx context.Context, name string, waitTimeout time.Duration) error {
	dir, err := d.vmDir(name)
	if err != nil {
		return err
	}
	mgr := d.manager()
	return requestGracefulShutdown(ctx, dir, waitTimeout, mgr.IsRunning, mgr.StopVM)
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
	dir, err := d.vmDir(name)
	if err != nil {
		return err
	}
	return d.manager().StopVM(ctx, dir, true, 5*time.Second)
}

func (d *Driver) Suspend(ctx context.Context, req driver.SuspendRequest) (driver.SuspendResult, error) {
	dir, err := d.vmDir(req.Ref.Name)
	if err != nil {
		return driver.SuspendResult{}, err
	}
	unlock, err := d.lockVM(ctx, dir)
	if err != nil {
		return driver.SuspendResult{}, err
	}
	defer unlock()
	info, err := d.manager().SuspendVM(ctx, dir)
	if err != nil {
		return driver.SuspendResult{}, err
	}
	return driver.SuspendResult{VMStateSize: info.VMStateSize, SavedAt: info.CreatedAt}, nil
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
