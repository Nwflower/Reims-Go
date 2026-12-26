package runner

import (
	"context"
	"errors"
	"strings"

	"github.com/Nwflower/reims-go/internal/macos/autoinstall/rules"
	"github.com/Nwflower/reims-go/internal/macos/autoinstall/vision"
)

// Stage 1: Wait for Recovery environment, skip optional language selector.
func (r *Runner) stepBootRecovery(ctx context.Context, wd *Watchdog) error {
	if err := r.waitIfPaused(ctx); err != nil {
		return err
	}
	r.setState(ctx, StageBootRecovery, StatusRunning, "Waiting for macOS Recovery screen", "")
	tel, _ := r.host.Telemetry(ctx, r.cfg.VM)
	if reason, detail, tripped := wd.Check(r.opts.NowFunc(), tel, StageBootRecovery, false); tripped {
		if err := r.pauseAndWaitResume(ctx, reason, "Watchdog halted boot: "+detail, detail); err != nil {
			return err
		}
		wd.ResetAfterResume(r.opts.NowFunc())
		return nil
	}
	img, meta, err := r.captureFull(ctx)
	if err != nil {
		if strings.Contains(err.Error(), "vm_not_running") || strings.Contains(err.Error(), "confirmation_required") {
			return r.sleep(ctx, r.opts.PollInterval)
		}
		return err
	}
	if meta.Blank || vision.DetectAppleProgress(img) {
		return r.sleep(ctx, r.opts.PollInterval)
	}

	menuScan, err := r.locator.ScanROI(ctx, img, "menu_bar", nil)
	if err != nil {
		return err
	}
	bodyScan, err := r.locator.ScanROI(ctx, img, "body", nil)
	if err != nil {
		return err
	}

	roiTexts := map[string]string{"menu_bar": menuScan.Text, "body": bodyScan.Text, "full": menuScan.Text + "\n" + bodyScan.Text}
	if rule, ok := r.rules.MatchScreen("recovery", roiTexts); ok {
		if rule.ID == "recovery.language" {
			if err := r.waitIfPaused(ctx); err != nil {
				return err
			}
			r.recordRule(rule.ID)
			if err := r.host.KeyPress(ctx, r.cfg.VM, "ret"); err != nil {
				return err
			}
			return r.sleep(ctx, r.opts.PostActionWait)
		}
		if rule.ID == "recovery.main" {
			r.setState(ctx, StageOfflineTerminal, StatusRunning, "Recovery ready; launching Terminal", "")
			return nil
		}
	}
	if _, _, hasUtil := rules.FindHit(menuScan.Lines, recoveryUtilitiesLabels, true); hasUtil || isTerminalMenuBar(menuScan.Text) {
		r.setState(ctx, StageOfflineTerminal, StatusRunning, "Recovery ready; launching Terminal", "")
		return nil
	}

	// Check if VM already reached provisioned first-boot, Login Screen, Desktop, or Setup Assistant (e.g. resumed mid-install).
	if hasBootMilestone(tel, "serial:provision_ready") || r.looksLikeLoginScreen(ctx, img) || r.looksLikeDesktop(ctx, img) || r.looksLikeSetupAssistant(ctx, img) {
		if r.isFinishInstallDone() {
			r.setState(ctx, StageSetupAssistant, StatusRunning, "Detected installed macOS screen", "")
		} else {
			r.setState(ctx, StageFinishInstall, StatusRunning, "Detected installed macOS first boot; exiting recovery", "")
		}
		return nil
	}
	return r.sleep(ctx, r.opts.PollInterval)
}

var recoveryUtilitiesLabels = []string{"Utilities", "实用工具", "工具程式", "ユーティリティ"}

var recoveryTerminalLabels = []string{"Terminal", "终端", "終端機", "ターミナル"}

func isTerminalMenuBar(menuText string) bool {
	for _, tok := range recoveryTerminalLabels {
		if rules.MatchPhrase(menuText, tok, true) {
			return true
		}
	}
	return false
}

func terminalLooksReady(termText string) bool {
	for _, tok := range []string{"-zsh", "-bash", "root#", "bash-", "zsh", "-sh-3.2#", "sh-3.2#", "-sh-3.2", "sh-3.2"} {
		if rules.MatchPhrase(termText, tok, false) {
			return true
		}
	}
	return false
}

// waitForTerminalReady polls up to maxChecks times for Terminal to become
// foreground and/or print a shell prompt. Returns (opened, shellReady, error).
func (r *Runner) waitForTerminalReady(ctx context.Context, maxChecks int) (bool, bool, error) {
	if maxChecks <= 0 {
		maxChecks = 1
	}
	opened := false
	for i := 0; i < maxChecks; i++ {
		if err := r.waitIfPaused(ctx); err != nil {
			return false, false, err
		}
		if err := r.sleep(ctx, r.opts.PostActionWait); err != nil {
			return false, false, err
		}
		wImg, wMeta, err := r.captureFull(ctx)
		if err != nil {
			if errors.Is(err, context.Canceled) || isPermissionDeniedError(err) ||
				strings.Contains(err.Error(), "vm_not_running") ||
				strings.Contains(err.Error(), "session_paused") ||
				strings.Contains(err.Error(), "user_takeover") {
				return false, false, err
			}
			continue
		}
		if wMeta.Blank {
			continue
		}
		if mScan, err := r.locator.ScanROI(ctx, wImg, "menu_bar", nil); err == nil && isTerminalMenuBar(mScan.Text) {
			opened = true
		}
		if tScan, err := r.locator.ScanROI(ctx, wImg, "terminal", nil); err == nil && terminalLooksReady(tScan.Text) {
			return true, true, nil
		}
		if r.opts.DisableSleep {
			break
		}
	}
	return opened, false, nil
}

func terminalPauseForRisk(kw, termText string) (string, string) {
	if kw == "no such file or directory" && strings.Contains(strings.ToLower(termText), "reimshelp") {
		return "offline_helper_missing", "未找到离线安装辅助盘（/Volumes/REIMSHELP/install.sh）。请确认挂载的是官方离线安装镜像（*-offline-installer.img）；本地 .dmg 或在线恢复镜像请点击「停止」后在恢复界面手动安装。"
	}
	return "terminal_safety_stop:" + kw, "恢复终端安全暂停（" + kw + "）"
}

// Stage 2A: Detect Recovery ready -> Shift+Cmd+T (fallback: Utilities -> Terminal) -> sh /Volumes/REIMSHELP/install.sh
func (r *Runner) stepOfflineTerminal(ctx context.Context, wd *Watchdog) error {
	if err := r.waitIfPaused(ctx); err != nil {
		return err
	}
	img, meta, err := r.captureFull(ctx)
	if err != nil {
		if strings.Contains(err.Error(), "vm_not_running") || strings.Contains(err.Error(), "confirmation_required") {
			return r.sleep(ctx, r.opts.PollInterval)
		}
		return err
	}
	if meta.Blank || vision.DetectAppleProgress(img) {
		return r.sleep(ctx, r.opts.PollInterval)
	}

	menuScan, err := r.locator.ScanROI(ctx, img, "menu_bar", nil)
	if err != nil {
		return err
	}
	terminalAlreadyOpen := false
	terminalForeground := isTerminalMenuBar(menuScan.Text)
	// If Terminal is already the foreground app (e.g. after resuming a paused session),
	// inspect its output directly instead of re-launching Terminal.
	if terminalForeground {
		termText := ""
		if termScan, err := r.locator.ScanROI(ctx, img, "terminal", nil); err == nil {
			termText = termScan.Text
			if rules.MatchPhrase(termScan.Text, "REIMS_INSTALLPKG_UNSUPPORTED", true) {
				r.markProvisionFallbackNeeded()
			}
			if kw, danger := rules.DetectTerminalHighRiskKeyword(termScan.Text); danger {
				r.terminalNotReadyPolls = 0
				reason, msg := terminalPauseForRisk(kw, termScan.Text)
				return r.pauseAndWaitResume(ctx, reason, msg, termScan.Text)
			}
			if terminalShowsInstallProgress(termScan.Text) {
				r.terminalNotReadyPolls = 0
				r.setState(ctx, StageInstallWait, StatusRunning, "正在写入 macOS 安装文件（自动监测跨重启进度）", "")
				return nil
			}
			if terminalLooksReady(termScan.Text) {
				r.terminalNotReadyPolls = 0
				terminalAlreadyOpen = true
			}
		}
		if !terminalAlreadyOpen {
			// Terminal is already foreground but shell prompt is not ready yet; wait a
			// bounded number of polls instead of re-launching Terminal or spinning forever.
			r.terminalNotReadyPolls++
			if !r.opts.DisableSleep && r.terminalNotReadyPolls <= 3 {
				return r.sleep(ctx, r.opts.PollInterval)
			}
			r.terminalNotReadyPolls = 0
			return r.pauseAndWaitResume(ctx, "terminal_not_ready", "终端已打开但未检测到命令提示符，请确认终端就绪后点击继续", termText)
		}
	} else {
		r.terminalNotReadyPolls = 0
	}

	if !terminalAlreadyOpen {
		_, utilPt, hasUtil := rules.FindHit(menuScan.Lines, recoveryUtilitiesLabels, true)
		bodyScan, _ := r.locator.ScanROI(ctx, img, "body", nil)
		roiTexts := map[string]string{"menu_bar": menuScan.Text, "body": bodyScan.Text, "full": menuScan.Text + "\n" + bodyScan.Text}
		matchedRule, hasRule := r.rules.MatchScreen("recovery", roiTexts)
		if hasRule && matchedRule.ID == "recovery.language" {
			if err := r.waitIfPaused(ctx); err != nil {
				return err
			}
			r.recordRule(matchedRule.ID)
			if err := r.host.KeyPress(ctx, r.cfg.VM, "ret"); err != nil {
				return err
			}
			return r.sleep(ctx, r.opts.PostActionWait)
		}
		recoveryReady := hasUtil || (hasRule && matchedRule.ID == "recovery.main")
		if !recoveryReady {
			// If install.sh already finished and rebooted into Login Screen or Setup Assistant while resumed, advance directly.
			tel, _ := r.host.Telemetry(ctx, r.cfg.VM)
			if hasBootMilestone(tel, "serial:provision_ready") || r.looksLikeLoginScreen(ctx, img) || r.looksLikeSetupAssistant(ctx, img) {
				if r.isFinishInstallDone() {
					r.setState(ctx, StageSetupAssistant, StatusRunning, "检测到系统首次启动，继续后续流程", "")
				} else {
					r.setState(ctx, StageFinishInstall, StatusRunning, "检测到系统首次启动，移除安装介质并重启", "")
				}
				return nil
			}
			return r.sleep(ctx, r.opts.PollInterval)
		}

		// 1. Primary path: launch Terminal via Shift+Cmd+T hotkey once Recovery is ready.
		if err := r.waitIfPaused(ctx); err != nil {
			return err
		}
		r.setState(ctx, StageOfflineTerminal, StatusRunning, "已识别恢复界面，使用快捷键打开终端", "")
		opened, shellReady := false, false
		if err := r.host.KeyPress(ctx, r.cfg.VM, "t", "shift", "meta_l"); err != nil {
			if errors.Is(err, context.Canceled) || isPermissionDeniedError(err) ||
				strings.Contains(err.Error(), "session_paused") ||
				strings.Contains(err.Error(), "user_takeover") {
				return err
			}
			// Non-fatal hotkey error: fall through cleanly to Utilities -> Terminal menu click.
		} else {
			var wErr error
			opened, shellReady, wErr = r.waitForTerminalReady(ctx, 3)
			if wErr != nil {
				return wErr
			}
		}
		if opened || shellReady {
			r.recordRule("recovery.open_terminal_hotkey")
			if !shellReady {
				checks := 3
				if r.opts.DisableSleep {
					checks = 1
				}
				o2, s2, wErr := r.waitForTerminalReady(ctx, checks)
				if wErr != nil {
					return wErr
				}
				opened = opened || o2
				shellReady = shellReady || s2
			}
		} else {
			// 2. Fallback path: open Utilities -> Terminal via OCR menu clicks.
			if !hasUtil {
				return r.pauseAndWaitResume(ctx, "terminal_open_failed", "快捷键未打开恢复终端，且未定位到「实用工具」菜单", menuScan.Text)
			}
			if err := r.waitIfPaused(ctx); err != nil {
				return err
			}
			r.setState(ctx, StageOfflineTerminal, StatusRunning, "快捷键未拉起终端，改由菜单打开终端", "")
			if err := r.clickOnImage(ctx, img, utilPt); err != nil {
				return err
			}
			if err := r.sleep(ctx, r.opts.PostActionWait); err != nil {
				return err
			}
			dropImg, _, err := r.captureFull(ctx)
			if err != nil {
				return err
			}
			dropScan, err := r.locator.ScanROI(ctx, dropImg, "menu_dropdown", &utilPt)
			if err != nil {
				return err
			}
			_, termPt, ok := rules.FindHit(dropScan.Lines, recoveryTerminalLabels, true)
			if !ok {
				return r.pauseAndWaitResume(ctx, "terminal_menu_missing", "未在「实用工具」下拉菜单中找到「终端」", dropScan.Text)
			}
			if err := r.waitIfPaused(ctx); err != nil {
				return err
			}
			if err := r.clickOnImage(ctx, dropImg, termPt); err != nil {
				return err
			}
			r.recordRule("recovery.open_terminal_menu_fallback")
			checks := 4
			if r.opts.DisableSleep {
				checks = 1
			}
			o2, s2, wErr := r.waitForTerminalReady(ctx, checks)
			if wErr != nil {
				return wErr
			}
			opened = o2
			shellReady = s2
		}
		if !shellReady {
			return r.pauseAndWaitResume(ctx, "terminal_not_ready", "恢复终端尚未显示命令提示符，请确认焦点在终端窗口后点击继续", menuScan.Text)
		}
	}

	// 3. Type REIMSHELP offline install command.
	if err := r.waitIfPaused(ctx); err != nil {
		return err
	}
	r.recordRule("recovery.offline_install_script")
	r.setState(ctx, StageOfflineTerminal, StatusRunning, "正在终端输入并运行离线安装脚本", "")
	if _, err := r.host.TypeText(ctx, r.cfg.VM, "sh /Volumes/REIMSHELP/install.sh\n"); err != nil {
		return err
	}

	// 4. Watch terminal output: proceed on formatting/extracting/startosinstall, pause immediately on non-empty disk or error.
	for attempt := 0; attempt < 25; attempt++ {
		if err := r.waitIfPaused(ctx); err != nil {
			return err
		}
		if err := r.sleep(ctx, r.opts.PollInterval); err != nil {
			return err
		}
		tImg, tMeta, err := r.captureFull(ctx)
		if err != nil {
			if strings.Contains(err.Error(), "vm_not_running") {
				r.setState(ctx, StageInstallWait, StatusRunning, "Installer rebooting into macOS install stage", "")
				return nil
			}
			return err
		}
		if tMeta.Blank || vision.DetectAppleProgress(tImg) {
			r.setState(ctx, StageInstallWait, StatusRunning, "macOS installation started", "")
			return nil
		}
		termScan, err := r.locator.ScanROI(ctx, tImg, "terminal", nil)
		if err != nil {
			return err
		}
		if rules.MatchPhrase(termScan.Text, "REIMS_INSTALLPKG_UNSUPPORTED", true) {
			r.markProvisionFallbackNeeded()
		}
		if kw, danger := rules.DetectTerminalHighRiskKeyword(termScan.Text); danger {
			reason, msg := terminalPauseForRisk(kw, termScan.Text)
			return r.pauseAndWaitResume(ctx, reason, msg, termScan.Text)
		}
		if terminalShowsInstallProgress(termScan.Text) {
			r.setState(ctx, StageInstallWait, StatusRunning, "正在写入 macOS 安装文件（自动监测跨重启进度）", "")
			return nil
		}
	}
	return r.pauseAndWaitResume(ctx, "terminal_unconfirmed", "未能确认终端内 install.sh 是否启动，查看终端后点继续", "")
}
