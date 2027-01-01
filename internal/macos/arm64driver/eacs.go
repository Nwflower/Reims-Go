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
	defaultEACSTimeout = 20 * time.Minute
	defaultDesktopWait = 15 * time.Minute
	defaultPollStep    = time.Second
)

var (
	_ driver.InstallSupervisor = (*Driver)(nil)

	reGPUFrames        = regexp.MustCompile(`\brt-presents [1-9]\d*\b`)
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
	p, err := readProfile(dir)
	if err != nil {
		return false, err
	}
	state := p.InstallState
	return state != nil && !state.UserStopped && state.Stage != "" && state.Stage != driver.InstallStageReady, nil
}

func (d *Driver) NeedsAutoContinue(name string) (bool, error) {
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

// A continuation can be queued behind an explicit stop or a delete/recreate.
// Carry the original directory identity through StartNext and recheck under lock.
type continuationKey struct{}

func sameVM(dir string, original os.FileInfo) bool {
	current, err := os.Stat(dir)
	return err == nil && os.SameFile(original, current) && driver.ReadOwnerDriver(dir) == DriverID
}

// prepareBootLocked is the only entry to finish-eacs. The caller keeps the
// external VM lock until launch has published the new runtime state.
func (d *Driver) prepareBootLocked(ctx context.Context, dir string, automatic bool) (Profile, error) {
	if err := ctx.Err(); err != nil {
		return Profile{}, err
	}
	if err := d.manager().CheckStopped(dir); err != nil {
		return Profile{}, err
	}
	p, err := readProfile(dir)
	if err != nil {
		return p, err
	}
	state := p.InstallState
	if automatic && state != nil && state.UserStopped {
		return p, context.Canceled
	}
	if state != nil && (state.UserStopped || state.LastError != "") {
		state.UserStopped = false
		state.LastError = ""
		if err := writeProfile(dir, p); err != nil {
			return p, err
		}
	}
	if !HasEACSFirstBoot(dir) {
		// finish-eacs may have removed both markers just before a client exit.
		if state != nil && state.NeedsEACS {
			for _, marker := range []string{"isc.pre-eacs", "aux.pre-eacs"} {
				if _, err := os.Stat(windowsVerbatimIfReserved(filepath.Join(dir, marker))); !os.IsNotExist(err) {
					return p, errors.New("cannot verify first-boot completion: incomplete or inaccessible EACS markers")
				}
			}
			err := completeFirstBoot(dir, &p)
			return p, err
		}
		return p, nil
	}
	helper, err := ResolveRestoreHelper(d.cfg())
	if err != nil {
		return p, err
	}
	outcome, err := runFinishEACS(ctx, helper, dir)
	if err != nil {
		if recoverErr := recoverFirstBoot(ctx, dir, p, err); recoverErr != nil {
			return p, recoverErr
		}
		outcome, err = runFinishEACS(ctx, helper, dir)
		if err != nil {
			return p, err
		}
	}
	if outcome.Status == "ready" {
		err := completeFirstBoot(dir, &p)
		return p, err
	}
	if state != nil {
		if outcome.Status == "first_boot_left" && p.Disk == "disk.img" {
			if _, err := os.Stat(filepath.Join(dir, firstBootDisk)); os.IsNotExist(err) {
				// Best effort, as after the restore: a full volume must not block the boot.
				if err := saveFirstBootDisk(ctx, dir); err != nil && ctx.Err() != nil {
					return p, err
				}
			}
		}
		state.Stage = driver.InstallStageFirstBoot
		if state.BaseConfig != "" {
			p.ConfigBlob = state.BaseConfig + ambrosiaConfigLoad
		}
	}
	return p, writeProfile(dir, p)
}

func completeFirstBoot(dir string, p *Profile) error {
	if err := os.Remove(filepath.Join(dir, firstBootDisk)); err != nil && !os.IsNotExist(err) {
		return err
	}
	promotePostEACSConfig(p)
	return writeProfile(dir, *p)
}

func saveInstallErrorLocked(dir string, err error) {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, fyrun.ErrAlreadyRunning) {
		return
	}
	p, readErr := readProfile(dir)
	if readErr == nil && p.InstallState != nil && !p.InstallState.UserStopped {
		p.InstallState.LastError = err.Error()
		_ = writeProfile(dir, p)
	}
}

func (d *Driver) installRunning(dir string, opts driver.SuperviseOptions) (bool, error) {
	if opts.LivePID != nil {
		pid, err := opts.LivePID(dir)
		if err != nil || pid > 0 {
			return pid > 0, err
		}
	}
	err := d.manager().CheckStopped(dir)
	if errors.Is(err, fyrun.ErrAlreadyRunning) {
		return true, nil
	}
	return false, err
}

// A nil unlock means the install was stopped, completed or removed.
func (d *Driver) lockPendingInstall(ctx context.Context, dir string, original os.FileInfo, opts driver.SuperviseOptions) (Profile, bool, func(), error) {
	unlock, err := d.lockVM(ctx, dir)
	if err != nil {
		return Profile{}, false, nil, err
	}
	if !sameVM(dir, original) {
		unlock()
		return Profile{}, false, nil, nil
	}
	p, err := readProfile(dir)
	if err != nil || p.InstallState == nil || p.InstallState.UserStopped {
		unlock()
		return p, false, nil, err
	}
	running, err := d.installRunning(dir, opts)
	if err != nil {
		unlock()
		return p, false, nil, err
	}
	return p, running, unlock, nil
}

// SuperviseInstall attaches to an existing boot. Only orphaned, stopped
// installs need a new boot. Never hold the VM lock while calling back into
// the app (StartNext takes it again), sleeping, or waiting for a process.
func (d *Driver) SuperviseInstall(ctx context.Context, name string, opts driver.SuperviseOptions) (result error) {
	dir, err := d.vmDir(name)
	if err != nil {
		return err
	}
	original, err := os.Stat(dir)
	if err != nil {
		return err
	}
	path := vmLockPath(dir) + ".watch"
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	locked, err := filelock.TryLock(f)
	if err != nil {
		return err
	}
	if !locked {
		return driver.ErrAlreadySupervised
	}
	defer filelock.Unlock(f)
	defer func() {
		if result != nil && ctx.Err() == nil {
			if unlock, e := d.lockVM(ctx, dir); e == nil {
				defer unlock()
				if sameVM(dir, original) {
					saveInstallErrorLocked(dir, result)
				}
			}
		}
	}()
	poll := opts.PollInterval
	if poll <= 0 {
		poll = defaultPollStep
	}
	timeout := opts.FirstBootTimeout
	if timeout <= 0 {
		timeout = defaultEACSTimeout
	}
	emit := func(u driver.InstallUpdate) {
		if opts.OnUpdate != nil {
			opts.OnUpdate(u)
		}
	}
	boots := 0
	deadline := time.Now().Add(timeout)
	announced := false
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		p, running, unlock, err := d.lockPendingInstall(ctx, dir, original, opts)
		if err != nil || unlock == nil {
			return err
		}
		if opts.ObserveOnly && !running {
			unlock()
			return nil
		}
		if !running && p.InstallState.NeedsEACS {
			p, err = d.prepareBootLocked(ctx, dir, true)
			if err != nil {
				unlock()
				return err
			}
		}
		if !p.InstallState.NeedsEACS {
			unlock()
			if opts.ObserveOnly {
				return nil
			}
			if !running {
				next := context.WithValue(ctx, continuationKey{}, original)
				if opts.StartNext != nil {
					err = opts.StartNext(next)
				} else {
					_, err = d.Start(next, driver.StartRequest{Ref: driver.NewVMRef(DriverID, name)})
				}
				if err != nil {
					live, checkErr := d.installRunning(dir, opts)
					if checkErr != nil || !live {
						return err
					}
				}
			}
			return d.waitDesktopFrameReady(ctx, dir, original, boots, poll, opts)
		}
		var wait func() error
		if !running {
			boots++
			if boots > eacsMaxTries {
				unlock()
				return fmt.Errorf("ARM64 EACS first boot did not complete after %d attempts", eacsMaxTries)
			}
			wait, err = d.launchHeadlessLocked(ctx, dir, p, boots, poll, timeout, opts)
			if err != nil {
				unlock()
				return err
			}
			deadline = time.Now().Add(timeout)
		}
		unlock()
		if !announced || wait != nil {
			announced = true
			emit(driver.InstallUpdate{BootCount: boots, Progress: driver.InstallProgress{
				Stage:    driver.InstallStageFirstBoot,
				Percent:  min(75, 15+boots*5),
				Headless: wait != nil,
				Summary: plugin.LocalizedText{
					ZhCN: "正在首次初始化 macOS，完成后自动重启",
					EnUS: "Initializing macOS for the first time. The VM will restart automatically.",
				},
			}})
		}
		if wait != nil {
			if err := wait(); err != nil {
				return err
			}
			continue
		}
		if time.Now().After(deadline) {
			return errors.New("timed out waiting for ARM64 macOS first boot")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(poll):
		}
	}
}

func (d *Driver) launchHeadlessLocked(ctx context.Context, dir string, p Profile, attempt int, poll, timeout time.Duration, opts driver.SuperviseOptions) (func() error, error) {
	if opts.StartNext != nil && opts.LivePID != nil {
		if err := os.Remove(filepath.Join(dir, "logs", "fyrun-serial.log")); err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		return func() error {
			if err := opts.StartNext(ctx); err != nil {
				return err
			}
			return d.waitHookedEACSAttempt(ctx, dir, poll, timeout, opts)
		}, nil
	}
	proc, err := d.manager().LaunchArm64VM(ctx, d.buildLaunchOptions(dir, p, true, "", nil), p.media(dir), attempt)
	if err != nil {
		return nil, err
	}
	// Kill only this attempt, never a replacement identified by directory.
	return func() error { return waitHeadlessEACSProcess(ctx, proc, dir, poll, timeout, proc.Kill) }, nil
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

// The monitor engine may buffer the serial port until shutdown. Its vGPU
// reports actual Metal presents separately from firmware plane submissions.
// Process logs append on reboot, so never count presents from an older boot.
func desktopFrameReady(dir string) bool {
	mgr := fyrun.Manager{}
	serial, _ := mgr.ReadLogs(dir, true)
	if reReimsPresentLine.MatchString(serial) {
		return true
	}
	log, _ := mgr.ReadLogs(dir, false)
	idx := strings.LastIndex(log, "[fyrun] ARM64 ")
	return idx >= 0 && reGPUFrames.MatchString(log[idx:])
}

func (d *Driver) waitDesktopFrameReady(ctx context.Context, dir string, original os.FileInfo, boots int, poll time.Duration, opts driver.SuperviseOptions) error {
	timeout := opts.FirstBootTimeout
	if timeout <= 0 {
		timeout = defaultDesktopWait
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(poll)
	defer ticker.Stop()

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
		p, running, unlock, err := d.lockPendingInstall(ctx, dir, original, opts)
		if err != nil || unlock == nil {
			return err
		}
		if !running {
			unlock()
			return errors.New("ARM64 macOS exited before desktop frame became ready")
		}
		if desktopFrameReady(dir) {
			p.InstallState = nil
			err = writeProfile(dir, p)
			unlock()
			if err != nil {
				return err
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
		unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return errors.New("timed out waiting for ARM64 macOS desktop first frame")
		case <-ticker.C:
		}
	}
}
