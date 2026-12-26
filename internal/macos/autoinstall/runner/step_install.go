package runner

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/macos/autoinstall/rules"
	"github.com/Nwflower/reims-go/internal/macos/autoinstall/vision"
	"github.com/Nwflower/reims-go/pkg/pluginsdk"
)

var installerCode207 = regexp.MustCompile(`(code[=:]|\bcode|errorcode)207([^0-9]|$)`)

// Older helper images only show Apple's error. New ones also mark a nonzero
// final exit, distinct from retrying without --installpackage.
func terminalInstallFailure(text string) (string, string) {
	output := rules.CompactText(text)
	// A manual retry or a successful fallback can leave an earlier error above
	// the current attempt in the same Terminal window.
	for _, progress := range []string{"sh/volumes/reimshelp/install.sh", "preparingtorunmacosinstaller", "preparing:"} {
		if i := strings.LastIndex(output, progress); i >= 0 {
			output = output[i+len(progress):]
		}
	}
	if installerCode207.MatchString(output) || strings.Contains(output, "需要互联网连接才能安装") ||
		strings.Contains(output, "aninternetconnectionisrequiredtoinstall") {
		return "offline_internet_required", "macOS 安装器需要互联网连接（Code 207）。请停止自动装机并关闭虚拟机，将网络设为 NAT，确认能访问 Apple 服务器后重新启动，在恢复终端重跑 sh /Volumes/REIMSHELP/install.sh。"
	}
	if strings.Contains(output, "reims_startosinstall_failed") ||
		(strings.Contains(output, "prepareforrecoveryfailed") && strings.HasSuffix(output, "#")) {
		return "startosinstall_failed", "startosinstall 已退出，macOS 安装未完成。请查看恢复终端中的错误，解决后重新运行安装脚本。"
	}
	return "", ""
}

func terminalShowsInstallProgress(text string) bool {
	for _, okToken := range []string{
		"detected blank VM disk",
		"Started erase on disk",
		"Finished erase on disk",
		"Using target volume",
		"Macintosh HD",
		"Formatting",
		"Extracting",
		"Copying",
		"SharedSupport",
		"startosinstall",
		"provision.pkg",
		"REIMS_INSTALLPKG_UNSUPPORTED",
		"Preparing to run macOS Installer",
	} {
		if rules.MatchPhrase(text, okToken, true) {
			return true
		}
	}
	return false
}

// Stage 3: Dual-signal monitor across 2–4 reboots & Win10 cold reboots:
//
//	Signal 1 (Zero-OCR): serial console milestone `serial:provision_ready`
//	Signal 2 (OCR fallback): Login Screen, Desktop, or Setup Assistant detection
//	guarded against false positives while Recovery Terminal is still running.
func (r *Runner) stepInstallWait(ctx context.Context, wd *Watchdog) error {
	r.setState(ctx, StageInstallWait, StatusRunning, "正在等待 macOS 跨重启安装完成", "")
	sawTerminal := false
	sawRebootOrProgress := false
	confirmStreak := 0
	const requiredConfirms = 2
	initialXNU := -1
	initialColdReboots := -1

	poll := r.pollStage(StageInstallWait, wd)
	for {
		if err := poll.begin(ctx); err != nil {
			return err
		}
		tel := poll.tel
		xnuCount := telemetryMilestoneCount(tel, "serial:xnu")
		if initialXNU < 0 {
			initialXNU = xnuCount
		} else if xnuCount != initialXNU && xnuCount > 0 {
			sawRebootOrProgress = true
		}
		if initialColdReboots < 0 {
			initialColdReboots = tel.ColdRebootCount
		} else if tel.ColdRebootCount > initialColdReboots {
			sawRebootOrProgress = true
		}

		// Signal 1 (Zero-OCR): one-shot LaunchDaemon emitted REIMS_PROVISION_BOOT_OK on first boot.
		if hasBootMilestone(tel, "serial:provision_ready") {
			wd.ResetRebootWindow(r.opts.NowFunc())
			r.recordRule("provision.serial_ready")
			r.setState(ctx, StageFinishInstall, StatusRunning, "检测到首启就绪信号，退出恢复模式并重启", "")
			return nil
		}

		img, _, err := poll.capture(ctx)
		if err != nil {
			return err
		}
		if img == nil {
			if poll.bootProgress {
				sawRebootOrProgress = true
				confirmStreak = 0
			}
			continue
		}

		// Guard: while Recovery or Terminal is still on screen, NEVER misclassify
		// terminal log timestamps or "Restarting..." lines as installed macOS.
		menuScan, _ := r.locator.ScanROI(ctx, img, "menu_bar", nil)
		titleScan, _ := r.locator.ScanROI(ctx, img, "title_band", nil)
		bodyScan, _ := r.locator.ScanROI(ctx, img, "body", nil)
		recovery := isRecoveryOrTerminalScreen(menuScan.Text, titleScan.Text, bodyScan.Text)
		output := titleScan.Text + "\n" + bodyScan.Text
		if recovery {
			// The prompt and the last error can be below the body crop.
			term, _ := r.locator.ScanROI(ctx, img, "terminal", nil)
			if term.Text != "" {
				output = term.Text
			}
		}
		if reason, msg := terminalInstallFailure(output); reason != "" {
			return r.pauseAndWaitResume(ctx, reason, msg, output)
		}
		if recovery {
			if rules.MatchPhrase(output, "REIMS_INSTALLPKG_UNSUPPORTED", true) {
				r.markProvisionFallbackNeeded()
			}
			sawTerminal = true
			confirmStreak = 0
			if err := poll.retry(ctx); err != nil {
				return err
			}
			continue
		}

		// Signal 2 (OCR fallback): evaluate installed macOS screens BEFORE
		// tripping non-fatal watchdog checks so a completed install landing on
		// Setup Assistant / Login Screen / Desktop advances cleanly instead of
		// falsely pausing on boot-cycle counts.
		modalScan, _ := r.locator.ScanROI(ctx, img, "modal", nil)
		actionScan, _ := r.locator.ScanROI(ctx, img, "action_bar", nil)
		loginScan, _ := r.locator.ScanROI(ctx, img, "login_band", nil)
		isDesktop := vision.DetectDesktopReady(menuScan.Lines, modalScan.Text)
		_, _, isLogin := r.detectLoginScreen(menuScan, titleScan, bodyScan, modalScan, loginScan)
		isLoginOrDesktop := isDesktop || isLogin
		isSetup := !isLoginOrDesktop && r.matchesSetupAssistant(menuScan, titleScan, bodyScan, modalScan, actionScan, loginScan)

		// If we observed Recovery Terminal earlier in this Stage 3 wait and have
		// not seen a reboot signal yet, guard Login/Desktop heuristics against
		// transient terminal frames; explicit Setup Assistant screens cannot
		// occur inside Recovery Terminal.
		if sawTerminal && !sawRebootOrProgress && !isSetup {
			confirmStreak = 0
			if err := poll.retry(ctx); err != nil {
				return err
			}
			continue
		}

		if isLoginOrDesktop || isSetup {
			confirmStreak++
			if confirmStreak >= requiredConfirms {
				wd.ResetRebootWindow(r.opts.NowFunc())
				if isLoginOrDesktop {
					r.recordRule("provision.login_or_desktop_detected")
					r.setState(ctx, StageFinishInstall, StatusRunning, "检测到系统首次启动，正在退出恢复模式并重启", "")
				} else {
					r.setState(ctx, StageFinishInstall, StatusRunning, "检测到设置助理，正在退出恢复模式并重启", "")
				}
				return nil
			}
			if sErr := r.sleep(ctx, 4*time.Second); sErr != nil {
				return sErr
			}
			continue
		}
		confirmStreak = 0

		if err := poll.retry(ctx); err != nil {
			return err
		}
	}
}

func (r *Runner) isFinishInstallDone() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cp.FinishInstallDone
}

func (r *Runner) markProvisionFallbackNeeded() {
	var (
		seq  uint64
		snap Checkpoint
		save bool
	)
	r.mu.Lock()
	if !r.cp.ProvisionFallbackNeeded {
		r.cp.ProvisionFallbackNeeded = true
		seq, snap = r.snapshotCheckpointLocked()
		save = true
	}
	r.mu.Unlock()
	if save {
		r.persistCheckpoint(seq, snap)
	}
}

func (r *Runner) isProvisionFallbackNeeded() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cp.ProvisionFallbackNeeded
}

func hasBootMilestone(tel pluginsdk.VMTelemetry, key string) bool {
	return telemetryMilestoneCount(tel, key) > 0
}

func telemetryMilestoneCount(tel pluginsdk.VMTelemetry, key string) int {
	for _, m := range tel.BootMilestones {
		if m.Key == key {
			if m.Count > 0 {
				return m.Count
			}
			return 1
		}
	}
	return 0
}

func finishInstallNeedsRestart(phase string, res map[string]any) bool {
	if !strings.EqualFold(strings.TrimSpace(phase), "normal") || res == nil {
		return true
	}
	// Only skip restart when the driver explicitly reported zero pending hardware/recovery changes.
	if _, hasFlags := res["installer_ejected"]; !hasFlags {
		return true
	}
	for _, k := range []string{"installer_ejected", "network_enabled", "upgraded_nvme", "recovery_pending", "helper_stripped"} {
		if v, _ := res[k].(bool); v {
			return true
		}
	}
	return false
}

// Stage 4: Eject installer, strip REIMSHELP & REIMSPROV, enable network (never mount REIMSTOOLS), and restart VM.
func (r *Runner) stepFinishInstall(ctx context.Context, wd *Watchdog) error {
	if err := r.waitIfPaused(ctx); err != nil {
		return err
	}
	if !r.isFinishInstallDone() {
		tel, _ := r.host.Telemetry(ctx, r.cfg.VM)
		r.setState(ctx, StageFinishInstall, StatusRunning, "正在退出恢复模式并启用网络", "")
		res, err := r.host.FinishInstall(ctx, r.cfg.VM)
		if err != nil {
			return err
		}
		r.mu.Lock()
		r.cp.FinishInstallDone = true
		seq, snap := r.snapshotCheckpointLocked()
		r.mu.Unlock()
		r.persistCheckpoint(seq, snap)

		if finishInstallNeedsRestart(tel.Phase, res) {
			if err := r.waitIfPaused(ctx); err != nil {
				return err
			}
			r.setState(ctx, StageFinishInstall, StatusRunning, "正在重启进入已安装的 macOS", "")
			if _, err := r.host.RestartVM(ctx, r.cfg.VM); err != nil {
				return err
			}
			wd.ResetRebootWindow(r.opts.NowFunc())
		}
	}
	nextMsg := "Waiting for Setup Assistant after restart"
	if r.cfg.IsRecoveryOnly() {
		nextMsg = "正在等待重启进入 macOS 系统"
	} else if r.cfg.HasProvisionDisk && !r.isProvisionFallbackNeeded() {
		nextMsg = "Waiting for macOS login screen after restart"
	}
	r.setState(ctx, StageSetupAssistant, StatusRunning, nextMsg, "")
	return r.sleep(ctx, r.opts.PostActionWait)
}
