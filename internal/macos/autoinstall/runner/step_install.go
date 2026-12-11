package runner

import (
	"context"
	"errors"
	"image"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/macos/autoinstall/rules"
	"github.com/Nwflower/reims-go/internal/macos/autoinstall/vision"
	"github.com/Nwflower/reims-go/pkg/pluginsdk"
)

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
	var prevFrame image.Image
	sawTerminal := false
	sawRebootOrProgress := false
	confirmStreak := 0
	requiredConfirms := 2
	if r.opts.DisableSleep {
		requiredConfirms = 1
	}
	initialXNU := -1
	initialColdReboots := -1

	checkWatchdog := func(tel pluginsdk.VMTelemetry, visualChanged bool) (bool, error) {
		if reason, detail, tripped := wd.Check(r.opts.NowFunc(), tel, StageInstallWait, visualChanged); tripped {
			if err := r.pauseAndWaitResume(ctx, reason, "Install watchdog paused: "+detail, detail); err != nil {
				return false, err
			}
			wd.ResetAfterResume(r.opts.NowFunc())
			return true, nil
		}
		return false, nil
	}

	for {
		if err := r.waitIfPaused(ctx); err != nil {
			return err
		}
		tel, _ := r.host.Telemetry(ctx, r.cfg.VM)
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

		img, meta, err := r.captureFull(ctx)
		visualChanged := false
		if err == nil && img != nil {
			if prevFrame != nil {
				visualChanged = vision.FrameDiffRatio(prevFrame, img) > 0.015
			}
			prevFrame = img
		}

		// Tolerate brief stopped state during Win10 WHPX cold reboots or installer restarts.
		if err != nil {
			if errors.Is(err, context.Canceled) || isPermissionDeniedError(err) ||
				strings.Contains(err.Error(), "session_paused") ||
				strings.Contains(err.Error(), "user_takeover") {
				return err
			}
			if resumed, wdErr := checkWatchdog(tel, visualChanged); wdErr != nil {
				return wdErr
			} else if resumed {
				continue
			}
			if strings.Contains(err.Error(), "vm_not_running") || strings.Contains(err.Error(), "confirmation_required") {
				sawRebootOrProgress = true
				confirmStreak = 0
				if sErr := r.sleep(ctx, r.opts.Stage3Interval); sErr != nil {
					return sErr
				}
				continue
			}
			return err
		}

		if meta.Blank || vision.DetectAppleProgress(img) {
			sawRebootOrProgress = true
			confirmStreak = 0
			if resumed, wdErr := checkWatchdog(tel, visualChanged); wdErr != nil {
				return wdErr
			} else if resumed {
				continue
			}
			if sErr := r.sleep(ctx, r.opts.Stage3Interval); sErr != nil {
				return sErr
			}
			continue
		}

		// Guard: while Recovery or Terminal is still on screen, NEVER misclassify
		// terminal log timestamps or "Restarting..." lines as installed macOS.
		menuScan, _ := r.locator.ScanROI(ctx, img, "menu_bar", nil)
		titleScan, _ := r.locator.ScanROI(ctx, img, "title_band", nil)
		bodyScan, _ := r.locator.ScanROI(ctx, img, "body", nil)
		if isRecoveryOrTerminalScreen(menuScan.Text, titleScan.Text, bodyScan.Text) {
			sawTerminal = true
			confirmStreak = 0
			if resumed, wdErr := checkWatchdog(tel, visualChanged); wdErr != nil {
				return wdErr
			} else if resumed {
				continue
			}
			if sErr := r.sleep(ctx, r.opts.Stage3Interval); sErr != nil {
				return sErr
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
			if resumed, wdErr := checkWatchdog(tel, visualChanged); wdErr != nil {
				return wdErr
			} else if resumed {
				continue
			}
			if sErr := r.sleep(ctx, r.opts.Stage3Interval); sErr != nil {
				return sErr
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

		if resumed, wdErr := checkWatchdog(tel, visualChanged); wdErr != nil {
			return wdErr
		} else if resumed {
			continue
		}

		if sErr := r.sleep(ctx, r.opts.Stage3Interval); sErr != nil {
			return sErr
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
