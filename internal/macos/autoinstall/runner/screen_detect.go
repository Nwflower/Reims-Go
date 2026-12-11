package runner

import (
	"context"
	"image"
	"regexp"
	"strings"

	"github.com/Nwflower/reims-go/internal/macos/autoinstall/ocr"
	"github.com/Nwflower/reims-go/internal/macos/autoinstall/rules"
	"github.com/Nwflower/reims-go/internal/macos/autoinstall/vision"
)

func (r *Runner) looksLikeSetupAssistant(ctx context.Context, img image.Image) bool {
	menuScan, _ := r.locator.ScanROI(ctx, img, "menu_bar", nil)
	titleScan, err := r.locator.ScanROI(ctx, img, "title_band", nil)
	if err != nil {
		return false
	}
	bodyScan, _ := r.locator.ScanROI(ctx, img, "body", nil)
	modalScan, _ := r.locator.ScanROI(ctx, img, "modal", nil)
	actionScan, _ := r.locator.ScanROI(ctx, img, "action_bar", nil)
	loginScan, _ := r.locator.ScanROI(ctx, img, "login_band", nil)
	return r.matchesSetupAssistant(menuScan, titleScan, bodyScan, modalScan, actionScan, loginScan)
}

func (r *Runner) matchesSetupAssistant(menuScan, titleScan, bodyScan, modalScan, actionScan, loginScan vision.ROIScan) bool {
	if isRecoveryOrTerminalScreen(menuScan.Text, titleScan.Text, bodyScan.Text) {
		return false
	}
	roiTexts := map[string]string{
		"menu_bar":   menuScan.Text,
		"modal":      modalScan.Text,
		"title_band": titleScan.Text,
		"body":       bodyScan.Text,
		"full":       strings.Join([]string{modalScan.Text, titleScan.Text, bodyScan.Text}, "\n"),
	}
	if r.rules != nil {
		if _, ok := r.rules.MatchScreen("setup_assistant", roiTexts); ok {
			return true
		}
	}
	return looksLikeSetupAssistantFallback(titleScan.Text, bodyScan.Text, actionScan.Text, loginScan.Text)
}

func looksLikeSetupAssistantFallback(titleText, bodyText, actionText, loginText string) bool {
	footer := actionText + "\n" + loginText
	for _, phrase := range []string{
		"set up your mac",
		"using voiceover",
		"command-option-f5",
		"view accessibility options",
		"旁白设置",
		"通过旁白",
		"听取如何通过",
		"查看辅助功能选项",
		"檢視輔助使用選項",
		"voiceoverを使って",
	} {
		if rules.MatchPhrase(footer, phrase, true) {
			return true
		}
	}
	// Detect the alphabetical Country/Region list in Setup Assistant when at
	// least two distinct entries appear together in body/title.
	regionText := titleText + "\n" + bodyText
	countryHits := 0
	for _, country := range []string{
		"阿尔巴尼亚", "阿尔及利亚", "阿富汗", "阿拉伯联合酋长国", "阿鲁巴", "阿塞拜疆",
		"阿爾巴尼亞", "阿爾及利亞",
		"afghanistan", "albania", "algeria", "andorra", "angola",
		"アイスランド", "アイルランド", "アゼルバイジャン", "アフガニスタン",
	} {
		if rules.MatchPhrase(regionText, country, true) {
			countryHits++
			if countryHits >= 2 {
				return true
			}
		}
	}
	return false
}

func (r *Runner) looksLikeDesktop(ctx context.Context, img image.Image) bool {
	menuScan, err := r.locator.ScanROI(ctx, img, "menu_bar", nil)
	if err != nil {
		return false
	}
	modalScan, _ := r.locator.ScanROI(ctx, img, "modal", nil)
	return vision.DetectDesktopReady(menuScan.Lines, modalScan.Text)
}

func (r *Runner) looksLikeLoginScreen(ctx context.Context, img image.Image) bool {
	menuScan, _ := r.locator.ScanROI(ctx, img, "menu_bar", nil)
	titleScan, err := r.locator.ScanROI(ctx, img, "title_band", nil)
	if err != nil {
		return false
	}
	bodyScan, _ := r.locator.ScanROI(ctx, img, "body", nil)
	modalScan, _ := r.locator.ScanROI(ctx, img, "modal", nil)
	loginScan, _ := r.locator.ScanROI(ctx, img, "login_band", nil)
	_, _, ok := r.detectLoginScreen(menuScan, titleScan, bodyScan, modalScan, loginScan)
	return ok
}

var (
	reLockClockTime   = regexp.MustCompile(`(?:[01]?\d|2[0-3])\s*[:：]\s*[0-5]\d`)
	reLogTimeWithSecs = regexp.MustCompile(`\d{1,2}\s*[:：]\s*\d{2}\s*[:：]\s*\d{2}`)
	reFourDigitYear   = regexp.MustCompile(`\b20\d{2}\b`)
	reLockDateEN      = regexp.MustCompile(`\b(?:mon|monday|tue|tuesday|wed|wednesday|thu|thursday|fri|friday|sat|saturday|sun|sunday|jan|january|feb|february|mar|march|apr|april|may|jun|june|jul|july|aug|august|sep|sept|september|oct|october|nov|november|dec|december)\b`)
	reLockDateCJK     = regexp.MustCompile(`(?:\d{1,2}\s*月\s*\d{1,2}\s*日|周\s*[一二三四五六日天]|星期\s*[一二三四五六日天]|[월화수목금토일]요일)`)
)

func compactRuneCount(s string) int {
	n := 0
	for _, r := range s {
		if r != ' ' && r != '\t' && r != '\n' && r != '\r' {
			n++
		}
	}
	return n
}

// isRecoveryOrTerminalScreen returns true when the frame clearly shows macOS
// Recovery utilities, Terminal, or startosinstall shell output.
func isRecoveryOrTerminalScreen(menuText, titleText, bodyText string) bool {
	for _, menuTok := range []string{
		"Terminal", "终端", "終端機", "ターミナル",
		"Utilities", "实用工具", "工具程式", "ユーティリティ",
		"Recovery", "恢复", "恢復",
		"Shell", "Edit", "编辑", "編輯", "File", "文件", "Window", "窗口", "視窗",
	} {
		if rules.MatchPhrase(menuText, menuTok, true) {
			return true
		}
	}
	combined := titleText + "\n" + bodyText
	if terminalLooksReady(combined) || terminalShowsInstallProgress(combined) {
		return true
	}
	for _, recTok := range []string{
		"Reinstall macOS", "重新安装 macOS", "重新安裝 macOS",
		"Disk Utility", "磁盘工具", "磁碟工具程式",
		"REIMSHELP", "REIMSPROV", "install.sh", "agreetolicense", "diskutil",
	} {
		if rules.MatchPhrase(combined, recTok, true) {
			return true
		}
	}
	return false
}

// looksLikeMacOSLockClockHeader matches the large centered date + clock header
// rendered in title_band (Y=8%–36%) on macOS Sonoma / Sequoia / Tahoe Lock and
// Login screens, strictly rejecting Terminal logs, Recovery, Desktop, and
// Setup Assistant screens.
func looksLikeMacOSLockClockHeader(menuText, titleText, bodyText string) bool {
	if strings.TrimSpace(titleText) == "" {
		return false
	}
	if isRecoveryOrTerminalScreen(menuText, titleText, bodyText) {
		return false
	}
	for _, nonLogin := range []string{"Finder", "访达", "訪達"} {
		if rules.MatchPhrase(menuText, nonLogin, true) {
			return false
		}
	}
	// On Sonoma/Sequoia/Tahoe Lock Screen, title_band holds ONLY the short date+clock
	// header (<= 40 non-space runes) and body (Y=26%-80%) is clean wallpaper (<= 16 runes).
	if compactRuneCount(titleText) > 40 || compactRuneCount(bodyText) > 16 {
		return false
	}
	// Terminal/log lines often include years (2026-...), seconds (08:54:12), or shell punctuation.
	if reFourDigitYear.MatchString(titleText) || reLogTimeWithSecs.MatchString(titleText) {
		return false
	}
	if strings.ContainsAny(titleText, `[]/\=%#$_;"<>|`) {
		return false
	}
	if !reLockClockTime.MatchString(titleText) {
		return false
	}
	low := strings.ToLower(titleText)
	return reLockDateCJK.MatchString(titleText) || reLockDateEN.MatchString(low)
}

// detectLoginScreen identifies the macOS Login Window (after Setup Assistant is
// skipped by REIMSPROV, including Sonoma/Sequoia/Tahoe's bottom-anchored login
// pill in login_band and large centered date+clock header in title_band) and
// returns an optional click point, whether the match has explicit password/user
// confidence (safe for DPAPI password injection), and whether a login screen
// was detected.
func (r *Runner) detectLoginScreen(menuScan, titleScan, bodyScan, modalScan, loginScan vision.ROIScan) (image.Point, bool, bool) {
	if isRecoveryOrTerminalScreen(menuScan.Text, titleScan.Text, bodyScan.Text) {
		return image.Point{}, false, false
	}
	scans := []vision.ROIScan{loginScan, bodyScan, modalScan, titleScan}
	var allLines []ocr.Line
	var textParts []string
	for _, sc := range scans {
		allLines = append(allLines, sc.Lines...)
		if sc.Text != "" {
			textParts = append(textParts, sc.Text)
		}
	}
	fullText := strings.Join(textParts, "\n")

	promptPhrases := []string{
		"Touch ID or Enter Password",
		"Your password is required to log in",
		"Enter Password",
		"触控 ID 或输入密码",
		"Touch ID 或输入密码",
		"你必须输入密码才能登录",
		"必须输入密码才能登录",
		"输入密码",
		"輸入密碼",
		"パスワードを入力",
	}
	if _, pt, ok := rules.FindHit(allLines, promptPhrases, true); ok {
		return pt, true, true
	}
	for _, phrase := range promptPhrases {
		if rules.MatchPhrase(fullText, phrase, true) {
			return image.Point{}, true, true
		}
	}

	// Only match account name inside bottom login_band when body is clean wallpaper
	// (never inside Terminal output where e.g. "test" + "Restarting..." appear).
	if compactRuneCount(bodyScan.Text) <= 24 {
		for _, name := range []string{strings.TrimSpace(r.cfg.FullName), strings.TrimSpace(r.cfg.AccountName)} {
			if len(name) < 2 {
				continue
			}
			if _, pt, ok := rules.FindHit(loginScan.Lines, []string{name}, false); ok {
				for _, chrome := range []string{"Shut Down", "Restart", "Sleep", "Cancel", "关机", "重新启动", "睡眠", "取消", "登录", "密码", "Password", "Log In"} {
					if rules.MatchPhrase(loginScan.Text, chrome, true) {
						return pt, true, true
					}
				}
			}
		}
	}

	// Sonoma/Sequoia/Tahoe Login Window renders a large centered date+clock
	// header in title_band even when the tiny frosted password pill at Y=90%
	// sits over complex wallpaper or low-contrast glass. Mark confident=false so
	// callers never blindly inject passwords without explicit prompt verification.
	if looksLikeMacOSLockClockHeader(menuScan.Text, titleScan.Text, bodyScan.Text) {
		return image.Point{}, false, true
	}
	return image.Point{}, false, false
}

// Stage 6: Close Keyboard Setup Assistant if open and require 2 consecutive desktop-ready frames.
func (r *Runner) stepDesktopReady(ctx context.Context) error {
	stableHits := 0
	for attempt := 0; attempt < 20; attempt++ {
		if err := r.waitIfPaused(ctx); err != nil {
			return err
		}
		img, meta, err := r.captureFull(ctx)
		if err != nil {
			if strings.Contains(err.Error(), "vm_not_running") || strings.Contains(err.Error(), "confirmation_required") {
				if sErr := r.sleep(ctx, r.opts.PollInterval); sErr != nil {
					return sErr
				}
				continue
			}
			return err
		}
		if meta.Blank {
			stableHits = 0
			if err := r.sleep(ctx, r.opts.PollInterval); err != nil {
				return err
			}
			continue
		}
		modalScan, err := r.locator.ScanROI(ctx, img, "modal", nil)
		if err != nil {
			return err
		}
		if rule, ok := r.rules.MatchScreen("desktop", map[string]string{"modal": modalScan.Text, "full": modalScan.Text}); ok {
			if err := r.waitIfPaused(ctx); err != nil {
				return err
			}
			r.recordRule(rule.ID)
			stableHits = 0
			if err := r.host.KeyPress(ctx, r.cfg.VM, "q", "meta_l"); err != nil {
				return err
			}
			if err := r.sleep(ctx, r.opts.PostActionWait); err != nil {
				return err
			}
			continue
		}
		menuScan, err := r.locator.ScanROI(ctx, img, "menu_bar", nil)
		if err != nil {
			return err
		}
		if vision.DetectDesktopReady(menuScan.Lines, modalScan.Text) {
			stableHits++
			if stableHits >= 2 {
				if err := r.waitIfPaused(ctx); err != nil {
					return err
				}
				r.setState(ctx, StageDesktopReady, StatusCompleted, "macOS desktop ready", "")
				_ = r.host.Notify(ctx, "macOS Auto-Install Complete", "macOS has reached a usable desktop")
				return nil
			}
		} else {
			stableHits = 0
		}
		if err := r.sleep(ctx, r.opts.PollInterval); err != nil {
			return err
		}
	}
	return r.pauseAndWaitResume(ctx, "desktop_unconfirmed", "Could not confirm desktop readiness after Setup Assistant", "")
}

func (r *Runner) completeRecoveryOnly(ctx context.Context) {
	r.recordRule("recovery_only.system_booted")
	r.setState(ctx, StageDesktopReady, StatusCompleted, "已完成恢复模式安装并进入 macOS，画面输入已解锁", "")
	_ = r.host.Notify(ctx, "macOS 恢复安装完成", "已自动退出恢复模式并进入系统，现在可操作画面")
}
