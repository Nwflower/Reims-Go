package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/dataroot"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/lifecycle"
	"github.com/Nwflower/reims-go/internal/plugin"
	vmsvc "github.com/Nwflower/reims-go/internal/service/vm"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

// startHandoffTimeout bounds how long `vm start` waits for the window to
// report back. Preparation can rebuild the OpenCore image before QEMU starts.
const startHandoffTimeout = 5 * time.Minute

func openCLILifecycle(cfg *config.Config) (*lifecycle.Service, func(), error) {
	mgr, router, err := openCLIPluginManager(cfg, false)
	if err != nil {
		return nil, nil, err
	}
	return lifecycle.New(mgr.Registry(), router, nil), mgr.Close, nil
}

func listReadOnlyVMs(ctx context.Context, cfg *config.Config) ([]driver.VMInfo, error) {
	mgr, router, err := bootstrapCLI(cfg, false, true)
	if err != nil {
		return nil, err
	}
	defer mgr.Close()
	return router.ListAllVMs(plugin.WithReadOnlyQuery(ctx))
}

var (
	spawnWatchInstallProcess = spawnDetachedCLI
	reStockRefusedCode       = regexp.MustCompile(`Apple's restore service refused this virtual device(?: \(restore error (-?\d+)\))?; the standard restore did not complete in the measured setup`)
	reRestoreUnfinished      = regexp.MustCompile(`^ARM macOS (?:system restore|installation) did not finish\b`)
)

// startVMWithWait resolves the VM, then hands it to the desktop window: the
// one already running, or a new one in the tray (`--background`). The window
// runs the GUI's StartVM, so a VM started from the command line gets Guest
// Tools and the Win10 cold-reboot watcher too; both need a process that stays
// up after this command exits.
//
// 显式传入管理器当前数据目录仍交给管理器；其他目录的桥接禁止直接启动。
func startVMWithWait(ctx context.Context, cfg *config.Config, driverID, name string, viaWindow, wait, headless bool) error {
	svc, closeService, err := openCLILifecycle(cfg)
	if err != nil {
		return err
	}
	defer closeService()
	d, vm, err := svc.Resolve(ctx, driverID, name)
	if err != nil {
		return err
	}
	if viaWindow && windowHandoffWorks {
		if err := startInWindow(ctx, cfg, vm.DriverID, vm.Name, headless); err != nil {
			return err
		}
		printRestoreRetryNotice(cfg.Locale, vm, os.Stdout)
		if !wait {
			return nil
		}
		sup, ok := d.(driver.InstallSupervisor)
		if !ok || sup == nil {
			return nil
		}
		needs, err := sup.NeedsContinuation(vm.Name)
		if err != nil || !needs {
			return err
		}
		return waitWindowVMReady(ctx, svc, sup, cfg.Locale, vm.Ref(), 2*time.Second, os.Stdout)
	}
	if err := requireDirectNetwork(vm); err != nil {
		return err
	}
	startCtx := vmstart.WithPrimaryDisplayOnly(ctx)
	if headless {
		startCtx = vmstart.WithHeadless(startCtx)
	}
	if _, err := svc.Start(startCtx, vm.Ref(), os.Stdout, os.Stderr); err != nil {
		return err
	}
	printRestoreRetryNotice(cfg.Locale, vm, os.Stdout)
	sup, ok := d.(driver.InstallSupervisor)
	if !ok || sup == nil {
		return nil
	}
	if wait {
		needs, err := sup.NeedsContinuation(vm.Name)
		if err != nil || !needs {
			return err
		}
		waitCtx, stop := signal.NotifyContext(ctx, os.Interrupt)
		defer stop()
		printer := newInstallMilestonePrinter(cfg.Locale, os.Stdout)
		err = sup.SuperviseInstall(waitCtx, vm.Name, driver.SuperviseOptions{
			StopAtFirstFrame: true,
			StartNext: func(nextCtx context.Context) error {
				nextStartCtx := vmstart.WithPrimaryDisplayOnly(nextCtx)
				if headless {
					nextStartCtx = vmstart.WithHeadless(nextStartCtx)
				}
				_, startErr := svc.Start(nextStartCtx, vm.Ref(), os.Stdout, os.Stderr)
				return startErr
			},
			OnUpdate: printer.Print,
		})
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return fmt.Errorf("%s", i18n.M(cfg.Locale, "cli.start.install_canceled", i18n.Vars{"name": vm.Name}))
			}
			return errors.New(localizeCLIInstallError(cfg.Locale, err.Error()))
		}
		return nil
	}
	autoCont, err := sup.NeedsAutoContinue(vm.Name)
	if err != nil {
		return err
	}
	if autoCont {
		if err := spawnWatchInstall(cfg.DataRoot, vm.DriverID, vm.Name, headless); err != nil {
			return err
		}
		fmt.Fprintln(os.Stdout, i18n.M(cfg.Locale, "cli.start.install_following", i18n.Vars{"name": vm.Name}))
	}
	return nil
}

func printRestoreRetryNotice(loc i18n.Locale, info driver.VMInfo, out io.Writer) {
	if out == nil || info.State == "running" || info.DriverData == nil {
		return
	}
	if retry, _ := info.DriverData["restore_retry_pending"].(bool); retry {
		fmt.Fprintln(out, i18n.M(loc, "cli.start.install_restore_retry", i18n.Vars{"name": info.Name}))
	}
}

func vmWindowReady(info driver.VMInfo) bool {
	if info.Ready != nil && *info.Ready {
		return true
	}
	if info.DriverData == nil {
		return false
	}
	stage, _ := info.DriverData["install_stage"].(string)
	setupReady, _ := info.DriverData["setup_window_ready"].(bool)
	return setupReady && (stage == driver.InstallStageFirstBoot || stage == driver.InstallStageSetupAssistant)
}

func waitWindowVMReady(ctx context.Context, svc *lifecycle.Service, sup driver.InstallSupervisor, loc i18n.Locale, ref driver.VMRef, interval time.Duration, out io.Writer) error {
	waitCtx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
	if interval <= 0 {
		interval = 2 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	seenLines := make(map[string]bool)

	for {
		_, _ = svc.Phase(waitCtx, ref)
		_, info, err := svc.Resolve(waitCtx, ref.DriverID, ref.Name)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return fmt.Errorf("%s", i18n.M(loc, "cli.start.install_canceled", i18n.Vars{"name": ref.Name}))
			}
			return err
		}
		if line := formatDriverDataMilestone(loc, info.DriverData); line != "" && !seenLines[line] && out != nil {
			seenLines[line] = true
			fmt.Fprintln(out, line)
		}
		if vmWindowReady(info) {
			return nil
		}
		installErr, _ := info.DriverData["install_error"].(string)
		if installErr != "" && info.State != "running" {
			return errors.New(localizeCLIInstallError(loc, installErr))
		}
		if needs, nerr := sup.NeedsContinuation(info.Name); nerr == nil && !needs {
			if info.State == "running" {
				return nil
			}
			if installErr != "" {
				return errors.New(localizeCLIInstallError(loc, installErr))
			}
			return fmt.Errorf("%s", i18n.M(loc, "cli.start.install_stopped", i18n.Vars{"name": ref.Name}))
		}
		select {
		case <-waitCtx.Done():
			return fmt.Errorf("%s", i18n.M(loc, "cli.start.install_canceled", i18n.Vars{"name": ref.Name}))
		case <-ticker.C:
		}
	}
}

func formatDriverDataMilestone(loc i18n.Locale, data map[string]any) string {
	if len(data) == 0 {
		return ""
	}
	step, _ := data["install_step_en"].(string)
	if loc == i18n.ZhCN {
		if zh, _ := data["install_step_zh"].(string); strings.TrimSpace(zh) != "" {
			step = zh
		}
	}
	step = strings.TrimSpace(step)
	if step == "" {
		return ""
	}
	if pct, ok := data["install_percent"].(int); ok && pct >= 0 && pct <= 100 {
		return i18n.M(loc, "cli.start.install_progress", i18n.Vars{"percent": pct, "step": step})
	}
	if pctF, ok := data["install_percent"].(float64); ok && pctF >= 0 && pctF <= 100 {
		return i18n.M(loc, "cli.start.install_progress", i18n.Vars{"percent": int(pctF), "step": step})
	}
	return i18n.M(loc, "cli.start.install_status", i18n.Vars{"step": step})
}

func watchInstallVM(ctx context.Context, cfg *config.Config, driverID, name string, headless bool) error {
	svc, closeService, err := openCLILifecycle(cfg)
	if err != nil {
		return err
	}
	defer closeService()
	d, vm, err := svc.Resolve(ctx, driverID, name)
	if err != nil {
		return err
	}
	sup, ok := d.(driver.InstallSupervisor)
	if !ok || sup == nil {
		fmt.Fprintln(os.Stdout, i18n.M(cfg.Locale, "cli.start.install_nothing", i18n.Vars{"name": vm.Name}))
		return nil
	}
	needs, err := sup.NeedsContinuation(vm.Name)
	if err != nil {
		return err
	}
	if !needs {
		fmt.Fprintln(os.Stdout, i18n.M(cfg.Locale, "cli.start.install_nothing", i18n.Vars{"name": vm.Name}))
		return nil
	}

	watchCtx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
	outW := vmstart.LineWriter(func(line string) { fmt.Fprintln(os.Stdout, line) })
	errW := vmstart.LineWriter(func(line string) { fmt.Fprintln(os.Stderr, line) })
	printer := newInstallMilestonePrinter(cfg.Locale, os.Stdout)
	err = sup.SuperviseInstall(watchCtx, vm.Name, driver.SuperviseOptions{
		StartNext: func(nextCtx context.Context) error {
			nextStartCtx := vmstart.WithPrimaryDisplayOnly(nextCtx)
			if headless {
				nextStartCtx = vmstart.WithHeadless(nextStartCtx)
			}
			_, startErr := svc.Start(nextStartCtx, vm.Ref(), outW, errW)
			return startErr
		},
		OnUpdate: printer.Print,
	})
	switch {
	case err == nil:
		return nil
	case errors.Is(err, driver.ErrAlreadySupervised):
		fmt.Fprintln(os.Stdout, i18n.M(cfg.Locale, "cli.start.install_already_supervised", i18n.Vars{"name": vm.Name}))
		return nil
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("%s", i18n.M(cfg.Locale, "cli.start.install_canceled", i18n.Vars{"name": vm.Name}))
	default:
		return errors.New(localizeCLIInstallError(cfg.Locale, err.Error()))
	}
}

func buildWatchInstallArgs(dataRoot, driverID, name string, headless bool) []string {
	var args []string
	if strings.TrimSpace(dataRoot) != "" {
		args = append(args, "--data-root", dataRoot)
	}
	args = append(args, "vm", "watch-install")
	if strings.TrimSpace(driverID) != "" {
		args = append(args, "--driver", driverID)
	}
	if headless {
		args = append(args, "--headless")
	}
	args = append(args, name)
	return args
}

func spawnWatchInstall(dataRoot, driverID, name string, headless bool) error {
	return spawnWatchInstallProcess(buildWatchInstallArgs(dataRoot, driverID, name, headless))
}

func localizeCLIInstallError(loc i18n.Locale, reason string) string {
	if strings.HasPrefix(reason, "ARM macOS SystemOS transfer incomplete") {
		return i18n.M(loc, "cli.start.install_transfer_incomplete", nil)
	}
	if reRestoreUnfinished.MatchString(reason) {
		return i18n.M(loc, "cli.start.install_restore_unfinished", nil)
	}
	if m := reStockRefusedCode.FindStringSubmatch(reason); len(m) == 2 {
		if strings.TrimSpace(m[1]) != "" {
			return i18n.M(loc, "cli.start.install_stock_refused", i18n.Vars{"code": strings.TrimSpace(m[1])})
		}
		return i18n.M(loc, "cli.start.install_stock_refused_nocode", nil)
	}
	return reason
}

type installMilestonePrinter struct {
	loc  i18n.Locale
	out  io.Writer
	seen map[string]bool
}

func newInstallMilestonePrinter(loc i18n.Locale, out io.Writer) *installMilestonePrinter {
	return &installMilestonePrinter{
		loc:  i18n.EffectiveLocale(loc),
		out:  out,
		seen: make(map[string]bool),
	}
}

func (p *installMilestonePrinter) Print(u driver.InstallUpdate) {
	if p == nil || p.out == nil {
		return
	}
	line := strings.TrimSpace(p.format(u))
	if line == "" || p.seen[line] {
		return
	}
	p.seen[line] = true
	fmt.Fprintln(p.out, line)
}

func (p *installMilestonePrinter) format(u driver.InstallUpdate) string {
	step := strings.TrimSpace(installMilestoneStepText(p.loc, u.Progress))
	if step == "" {
		return ""
	}
	if u.Progress.Percent >= 0 && u.Progress.Percent <= 100 && u.Progress.Stage != driver.InstallStageReady {
		return i18n.M(p.loc, "cli.start.install_progress", i18n.Vars{
			"percent": u.Progress.Percent,
			"step":    step,
		})
	}
	return i18n.M(p.loc, "cli.start.install_status", i18n.Vars{"step": step})
}

func installMilestoneStepText(loc i18n.Locale, prog driver.InstallProgress) string {
	switch prog.Stage {
	case driver.InstallStageRestorePending:
		return i18n.M(loc, "cli.start.install_phase_pending", nil)
	case driver.InstallStageRestoring:
		if prog.CompleteMarkerSeen {
			return i18n.M(loc, "cli.start.install_phase_restore_done", nil)
		}
		switch prog.PhaseKey {
		case "formatting":
			return i18n.M(loc, "cli.start.install_phase_formatting", nil)
		case "writing_image":
			if prog.ImageTotalMiB > 0 {
				return i18n.M(loc, "cli.start.install_phase_writing_mib", i18n.Vars{
					"done":  prog.ImageDoneMiB,
					"total": prog.ImageTotalMiB,
				})
			}
			return i18n.M(loc, "cli.start.install_phase_writing", nil)
		case "boot_policy":
			return i18n.M(loc, "cli.start.install_phase_boot_policy", nil)
		case "sealing":
			return i18n.M(loc, "cli.start.install_phase_sealing", nil)
		default:
			return i18n.M(loc, "cli.start.install_phase_booting", nil)
		}
	case driver.InstallStageFirstBoot:
		if prog.BundleRepairRestart {
			return i18n.M(loc, "cli.start.install_phase_first_boot_done", nil)
		}
		return i18n.M(loc, "cli.start.install_phase_first_boot", nil)
	case driver.InstallStageSetupAssistant:
		if prog.FrameReady {
			return i18n.M(loc, "cli.start.install_phase_setup_ready", nil)
		}
		return i18n.M(loc, "cli.start.install_phase_opening_window", nil)
	case driver.InstallStageReady:
		return i18n.M(loc, "cli.start.install_phase_system_ready", nil)
	default:
		if loc == i18n.ZhCN && strings.TrimSpace(prog.Summary.ZhCN) != "" {
			return strings.TrimSpace(prog.Summary.ZhCN)
		}
		if strings.TrimSpace(prog.Summary.EnUS) != "" {
			return strings.TrimSpace(prog.Summary.EnUS)
		}
		return strings.TrimSpace(prog.Stage)
	}
}

func actionVM(ctx context.Context, cfg *config.Config, driverID, name, action string, params map[string]any) error {
	svc, closeService, err := openCLILifecycle(cfg)
	if err != nil {
		return err
	}
	defer closeService()
	_, err = svc.InvokeAction(ctx, driver.VMRef{DriverID: driverID, Name: name}, action, params)
	return err
}

func setVM(ctx context.Context, cfg *config.Config, driverID, name string, changes map[string]any, hasExtraOpts bool) error {
	svc, closeService, err := openCLILifecycle(cfg)
	if err != nil {
		return err
	}
	defer closeService()
	if hasExtraOpts {
		drv, vm, err := svc.Resolve(ctx, driverID, name)
		if err != nil {
			return err
		}
		if !driverSupportsOptFlag(drv.ID()) {
			return fmt.Errorf("--opt is not supported by the %s driver; use its dedicated flags instead", drv.ID())
		}
		return svc.Set(ctx, vm.Ref(), changes, os.Stdout, os.Stderr)
	}
	return svc.Set(ctx, driver.VMRef{DriverID: driverID, Name: name}, changes, os.Stdout, os.Stderr)
}

func deleteVM(ctx context.Context, cfg *config.Config, driverID, name string, keepFiles bool) error {
	svc, closeService, err := openCLILifecycle(cfg)
	if err != nil {
		return err
	}
	defer closeService()
	return svc.Delete(ctx, driver.VMRef{DriverID: driverID, Name: name}, keepFiles, os.Stdout, os.Stderr)
}

func resizeVM(ctx context.Context, cfg *config.Config, driverID, name, newSize string) (driver.DiskResizeResult, error) {
	svc, closeService, err := openCLILifecycle(cfg)
	if err != nil {
		return driver.DiskResizeResult{}, err
	}
	defer closeService()
	return svc.ResizeDisk(ctx, driver.VMRef{DriverID: driverID, Name: name}, newSize, os.Stdout, os.Stderr)
}

func compactVM(ctx context.Context, cfg *config.Config, driverID, name string) (driver.DiskCompactResult, error) {
	svc, closeService, err := openCLILifecycle(cfg)
	if err != nil {
		return driver.DiskCompactResult{}, err
	}
	defer closeService()
	return svc.CompactDisk(ctx, driver.VMRef{DriverID: driverID, Name: name}, os.Stdout, os.Stderr)
}

func stopVM(ctx context.Context, cfg *config.Config, driverID, name string, force bool) error {
	svc, closeService, err := openCLILifecycle(cfg)
	if err != nil {
		return err
	}
	defer closeService()
	return vmsvc.StopResult(svc.Stop(ctx, driver.VMRef{DriverID: driverID, Name: name}, force, os.Stdout, os.Stderr))
}

func startInWindow(ctx context.Context, cfg *config.Config, driverID, name string, headless bool) error {
	return runInWindow(ctx, cfg, driverID, name, false, headless)
}

func runInWindow(ctx context.Context, cfg *config.Config, driverID, name string, resume, headless bool) error {
	if os.Getenv("REIMS_GO_FIRST_RUN") == "1" {
		return errors.New("isolated CLI cannot use desktop handoff")
	}
	prefix := "cli.start."
	if resume {
		prefix = "cli.resume."
	}
	// 使用管理器的规范目录，避免同目录的大小写或 Junction 别名使结果路径被拒绝。
	if desktop, err := config.Load(""); err == nil && dataroot.SamePath(cfg.DataRoot, desktop.DataRoot) {
		copy := *cfg
		copy.DataRoot = desktop.DataRoot
		cfg = &copy
	}
	if err := os.MkdirAll(cfg.TempDir(), 0o755); err != nil {
		return err
	}
	result := filepath.Join(cfg.TempDir(), fmt.Sprintf("cli-start-%d.json", time.Now().UnixNano()))
	w := WindowArgs{DataRoot: cfg.DataRoot, StartVM: name, StartDriver: driverID, StartResult: result, Headless: headless}
	if resume {
		w.StartVM, w.ResumeVM = "", name
	}
	w.Background = true
	fmt.Fprintln(os.Stderr, i18n.M(cfg.Locale, prefix+"spawning_tray", i18n.Vars{"name": name}))
	if err := spawnWindow(w.Args()); err != nil {
		_ = os.Remove(result) // A running Core can also return the rejection synchronously.
		return err
	}

	ctx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
	res, err := waitStartResult(ctx, result, startHandoffTimeout)
	switch {
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("%s", i18n.M(cfg.Locale, prefix+"canceled", i18n.Vars{"name": name}))
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("%s", i18n.M(cfg.Locale, prefix+"timeout", i18n.Vars{"name": name, "timeout": startHandoffTimeout}))
	case err != nil:
		return err
	}
	if !res.OK {
		return errors.New(res.Error)
	}
	// Guest Tools only connects once macOS is up and its agent runs, so say
	// what this process can know: who now looks after the VM.
	fmt.Println(i18n.M(cfg.Locale, prefix+"managed_ok", i18n.Vars{"name": name}))
	return nil
}

// waitStartResult polls for the window's StartResult file and removes it.
// The window writes it with a rename, so any file seen is complete.
func waitStartResult(ctx context.Context, path string, timeout time.Duration) (StartResult, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		if b, err := os.ReadFile(path); err == nil {
			_ = os.Remove(path)
			var res StartResult
			if err := json.Unmarshal(b, &res); err != nil {
				return StartResult{}, fmt.Errorf("unreadable start result %s: %w", path, err)
			}
			return res, nil
		}
		select {
		case <-ctx.Done():
			return StartResult{}, ctx.Err()
		case <-tick.C:
		}
	}
}

func canHandoffDataRoot(root string) bool {
	if os.Getenv("REIMS_GO_FIRST_RUN") == "1" {
		return false
	}
	cfg, err := config.Load("")
	return err == nil && dataroot.SamePath(root, cfg.DataRoot)
}
