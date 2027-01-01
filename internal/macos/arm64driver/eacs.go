package arm64driver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/filelock"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
	"github.com/Nwflower/reims-go/internal/plugin"
)

const (
	eacsMaxTries       = 20
	eacsWatchLockName  = ".arm64-watch.lock"
	defaultEACSTimeout = 20 * time.Minute
	defaultDesktopWait = 15 * time.Minute
	defaultPollStep    = time.Second
)

var (
	_ driver.InstallSupervisor = (*Driver)(nil)

	reReimsPresentLine = regexp.MustCompile(`ReimsGraphics: present ([1-9]\d*) shown, status 0`)
)

// detectEraserCrash matches the macOS EACS template-migration eraser crash
// signature documented in reims-restore (when macOS fails to name the disk
// before eraser runs and hangs on the logo bar without resetting).
func detectEraserCrash(serialText string) bool {
	return strings.Contains(serialText, "com.apple.eacs") &&
		(strings.Contains(serialText, "EXC_CRASH") || strings.Contains(serialText, "Service exited due to SIG")) ||
		strings.Contains(serialText, "AppleKeyStore: eraser crashed") ||
		strings.Contains(serialText, "eacs_eraser_crashed")
}

func (d *Driver) NeedsContinuation(name string) (bool, error) {
	dir, err := d.vmDir(name)
	if err != nil {
		return false, err
	}
	if HasEACSFirstBoot(dir) {
		return true, nil
	}
	p, err := readProfile(dir)
	if err != nil {
		return false, err
	}
	return p.InstallState != nil && p.InstallState.Stage != "" && p.InstallState.Stage != driver.InstallStageReady, nil
}

func (d *Driver) NeedsAutoContinue(name string) (bool, error) {
	dir, err := d.vmDir(name)
	if err != nil {
		return false, err
	}
	p, err := readProfile(dir)
	if err != nil {
		return false, err
	}
	if p.InstallState != nil && p.InstallState.UserStopped {
		return false, nil
	}
	return d.NeedsContinuation(name)
}

func promotePostEACSConfig(p *Profile) {
	if p.InstallState != nil && p.InstallState.FullConfig != "" {
		p.ConfigBlob = p.InstallState.FullConfig + ambrosiaConfigLoad
	} else if p.InstallState != nil && p.InstallState.BaseConfig != "" {
		p.ConfigBlob = p.InstallState.BaseConfig + ambrosiaConfigLoad
	}
	if p.InstallState != nil {
		p.InstallState.NeedsEACS = false
		p.InstallState.Stage = driver.InstallStageSetupAssistant
		p.InstallState.LastError = ""
	}
}

// finishEACSBeforeStart checks and finalizes a completed EACS first boot before
// a normal start so even a manual CLI restart transitions cleanly to desktop.
func (d *Driver) finishEACSBeforeStart(ctx context.Context, dir string, p *Profile) error {
	if !HasEACSFirstBoot(dir) {
		return nil
	}
	helper, err := ResolveRestoreHelper(d.cfg())
	if err != nil {
		return err
	}
	outcome, err := runFinishEACS(ctx, helper, dir)
	if err != nil {
		return err
	}
	if outcome.Status == "ready" {
		promotePostEACSConfig(p)
		return writeProfile(dir, *p)
	}
	return nil
}

// SuperviseInstall drives the headless FyRun EACS first-boot finish/retry cycle
// (zero QEMU) and promotes the VM into full Metal-accelerated Setup Assistant.
func (d *Driver) SuperviseInstall(ctx context.Context, name string, opts driver.SuperviseOptions) error {
	dir, err := d.vmDir(name)
	if err != nil {
		return err
	}
	lockFile, err := os.OpenFile(filepath.Join(dir, eacsWatchLockName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	locked, err := filelock.TryLock(lockFile)
	if err != nil {
		_ = lockFile.Close()
		return err
	}
	if !locked {
		_ = lockFile.Close()
		return driver.ErrAlreadySupervised
	}
	defer func() {
		filelock.Unlock(lockFile)
		_ = lockFile.Close()
	}()

	helper, err := ResolveRestoreHelper(d.cfg())
	if err != nil {
		return err
	}
	poll := opts.PollInterval
	if poll <= 0 {
		poll = defaultPollStep
	}
	bootTimeout := opts.FirstBootTimeout
	if bootTimeout <= 0 {
		bootTimeout = defaultEACSTimeout
	}
	emit := func(u driver.InstallUpdate) {
		if opts.OnUpdate != nil {
			opts.OnUpdate(u)
		}
	}

	boots := 0
	for HasEACSFirstBoot(dir) {
		if err := ctx.Err(); err != nil {
			return err
		}
		outcome, err := runFinishEACS(ctx, helper, dir)
		if err != nil {
			return err
		}
		if outcome.Status == "ready" {
			p, readErr := readProfile(dir)
			if readErr != nil {
				return readErr
			}
			promotePostEACSConfig(&p)
			if err := writeProfile(dir, p); err != nil {
				return err
			}
			emit(driver.InstallUpdate{
				BootCount: boots,
				Progress: driver.InstallProgress{
					Stage:              driver.InstallStageFirstBoot,
					CompleteMarkerSeen: true,
					Percent:            80,
					Summary: plugin.LocalizedText{
						ZhCN: "ARM64 macOS 首次 Data 卷初始化完成，正在启动图形桌面",
						EnUS: "ARM64 macOS Data volume initialization complete; launching desktop",
					},
				},
			})
			break
		}
		boots++
		if boots > eacsMaxTries {
			return fmt.Errorf("ARM64 EACS first boot did not complete after %d attempts", eacsMaxTries)
		}
		emit(driver.InstallUpdate{
			BootCount: boots,
			Progress: driver.InstallProgress{
				Stage:    driver.InstallStageFirstBoot,
				Headless: true,
				Percent:  min(75, 15+boots*5),
				Step:     outcome.Message,
				Summary: plugin.LocalizedText{
					ZhCN: fmt.Sprintf("正在运行首次初始化启动（第 %d 次，完成后自动重启）", boots),
					EnUS: fmt.Sprintf("Running headless first-boot initialization (attempt %d)", boots),
				},
			},
		})
		if err := d.runHeadlessEACSAttempt(ctx, dir, boots, poll, bootTimeout, opts); err != nil {
			return err
		}
	}

	if opts.ObserveOnly {
		return nil
	}
	if opts.StartNext != nil {
		if err := opts.StartNext(ctx); err != nil {
			return err
		}
	} else if !d.manager().IsRunning(dir) {
		if _, err := d.Start(ctx, driver.StartRequest{Ref: driver.NewVMRef(DriverID, name)}); err != nil {
			return err
		}
	}

	return d.waitDesktopFrameReady(ctx, dir, boots, poll, opts)
}

func (d *Driver) runHeadlessEACSAttempt(ctx context.Context, dir string, attempt int, poll, timeout time.Duration, opts driver.SuperviseOptions) error {
	p, err := readProfile(dir)
	if err != nil {
		return err
	}
	if p.InstallState != nil && p.InstallState.BaseConfig != "" {
		p.ConfigBlob = p.InstallState.BaseConfig + ambrosiaConfigLoad
	}
	serialPath := filepath.Join(dir, "logs", "fyrun-serial.log")
	if err := os.Remove(serialPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("reset EACS serial log before attempt %d: %w", attempt, err)
	}
	if opts.StartNext != nil && opts.LivePID != nil {
		// Test hook path: allow unit tests to drive headless boots without spawning fyrun.exe.
		if err := opts.StartNext(ctx); err != nil {
			return err
		}
		return d.waitHookedEACSAttempt(ctx, dir, poll, timeout, opts)
	}

	mgr := d.manager()
	launchOpts := d.buildLaunchOptions(dir, p, true, "", nil)
	proc, err := mgr.LaunchArm64VM(ctx, launchOpts, p.media(dir), attempt)
	if err != nil {
		return err
	}
	return waitHeadlessEACSProcess(ctx, proc, dir, poll, timeout, func() error {
		return mgr.StopVM(context.Background(), dir, true, 5*time.Second)
	})
}

type eraserCrashScanner struct {
	path      string
	offset    int64
	tail      string
	seenEACS  bool
	seenCrash bool
}

func (s *eraserCrashScanner) Check() bool {
	f, err := os.Open(s.path)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return false
	}
	if info.Size() < s.offset {
		s.offset = 0
		s.tail = ""
		s.seenEACS = false
		s.seenCrash = false
	}
	if info.Size() == s.offset {
		return false
	}
	if _, err := f.Seek(s.offset, io.SeekStart); err != nil {
		return false
	}
	chunk, err := io.ReadAll(f)
	if err != nil || len(chunk) == 0 {
		return false
	}
	s.offset += int64(len(chunk))
	window := s.tail + string(chunk)
	if detectEraserCrash(window) {
		return true
	}
	// The two markers can be far apart and arrive in either order.
	s.seenEACS = s.seenEACS || strings.Contains(window, "com.apple.eacs")
	s.seenCrash = s.seenCrash || strings.Contains(window, "EXC_CRASH") || strings.Contains(window, "Service exited due to SIG")
	if s.seenEACS && s.seenCrash {
		return true
	}
	const overlap = 128
	if len(window) > overlap {
		s.tail = window[len(window)-overlap:]
	} else {
		s.tail = window
	}
	return false
}

func waitHeadlessEACSProcess(
	ctx context.Context,
	proc fyrun.ManagedProcess,
	dir string,
	poll, timeout time.Duration,
	stop func() error,
) error {
	doneCh := make(chan struct{})
	go func() {
		_, _ = proc.Wait()
		close(doneCh)
	}()

	stopAndWait := func() {
		if stop == nil || stop() != nil {
			_ = proc.Kill()
		}
		select {
		case <-doneCh:
			return
		case <-time.After(5 * time.Second):
			_ = proc.Kill()
			select {
			case <-doneCh:
			case <-time.After(2 * time.Second):
			}
		}
	}

	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	scanner := eraserCrashScanner{path: filepath.Join(dir, "logs", "fyrun-serial.log")}

	for {
		select {
		case <-ctx.Done():
			stopAndWait()
			return ctx.Err()
		case <-doneCh:
			return nil
		case <-deadline.C:
			stopAndWait()
			return nil
		case <-ticker.C:
			if scanner.Check() {
				stopAndWait()
				return nil
			}
		}
	}
}

func (d *Driver) waitHookedEACSAttempt(ctx context.Context, dir string, poll, timeout time.Duration, opts driver.SuperviseOptions) error {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	scanner := eraserCrashScanner{path: filepath.Join(dir, "logs", "fyrun-serial.log")}
	for {
		pid, err := opts.LivePID(dir)
		if err != nil || pid <= 0 {
			return nil
		}
		if scanner.Check() {
			if opts.KillProcess != nil {
				_ = opts.KillProcess(dir)
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			if opts.KillProcess != nil {
				_ = opts.KillProcess(dir)
			}
			return nil
		case <-ticker.C:
		}
	}
}

func (d *Driver) waitDesktopFrameReady(ctx context.Context, dir string, boots int, poll time.Duration, opts driver.SuperviseOptions) error {
	timeout := opts.FirstBootTimeout
	if timeout <= 0 {
		timeout = defaultDesktopWait
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	serialPath := filepath.Join(dir, "logs", "fyrun-serial.log")

	emit := func(u driver.InstallUpdate) {
		if opts.OnUpdate != nil {
			opts.OnUpdate(u)
		}
	}
	emit(driver.InstallUpdate{
		BootCount: boots,
		Progress: driver.InstallProgress{
			Stage:   driver.InstallStageSetupAssistant,
			Percent: 90,
			Summary: plugin.LocalizedText{
				ZhCN: "正在启动 macOS ARM64 图形桌面（约 2–3 分钟）",
				EnUS: "Starting macOS ARM64 graphical desktop (about 2–3 minutes)",
			},
		},
	})

	for {
		if raw, err := os.ReadFile(serialPath); err == nil && reReimsPresentLine.Match(raw) {
			p, readErr := readProfile(dir)
			if readErr == nil && p.InstallState != nil {
				p.InstallState = nil
				_ = writeProfile(dir, p)
			}
			emit(driver.InstallUpdate{
				BootCount: boots,
				Done:      true,
				Progress: driver.InstallProgress{
					Stage:      driver.InstallStageReady,
					FrameReady: true,
					Percent:    100,
					Summary: plugin.LocalizedText{
						ZhCN: "macOS ARM64 已就绪，可在窗口中完成设置助理",
						EnUS: "macOS ARM64 is ready; finish Setup Assistant in the VM window",
					},
				},
			})
			return nil
		}
		if opts.LivePID != nil {
			if pid, err := opts.LivePID(dir); err != nil || pid <= 0 {
				return errors.New("ARM64 macOS exited before desktop frame became ready")
			}
		} else if !d.manager().IsRunning(dir) {
			return errors.New("ARM64 macOS exited before desktop frame became ready")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return errors.New("timed out waiting for ARM64 macOS desktop first frame")
		case <-ticker.C:
		}
	}
}

// Keep unused-import guard clean when fyrun is referenced by helper methods.
var _ = fyrun.ExitCodeReboot
