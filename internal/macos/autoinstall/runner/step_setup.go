package runner

import (
	"context"
	"errors"
	"image"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/macos/autoinstall/hostclient"
	"github.com/Nwflower/reims-go/internal/macos/autoinstall/ocr"
	"github.com/Nwflower/reims-go/internal/macos/autoinstall/rules"
	"github.com/Nwflower/reims-go/internal/macos/autoinstall/vision"
	"github.com/Nwflower/reims-go/pkg/pluginsdk"
)

// Stage 5: In recovery_only mode, confirm macOS booted post-restart and release
// input cleanly. In full mode, unlock Login Screen via TypeSecret and run
// the declarative JSON rule loop for any remaining Setup Assistant pages.
func (r *Runner) stepSetupAssistant(ctx context.Context, wd *Watchdog) error {
	lastRuleID := ""
	sameRuleRetries := 0
	unknownStreak := 0
	loginAttempts := 0
	clockWakeAttempted := false

	checkWatchdog := func(tel pluginsdk.VMTelemetry) (bool, error) {
		if reason, detail, tripped := wd.Check(r.opts.NowFunc(), tel, StageSetupAssistant, false); tripped {
			if err := r.pauseAndWaitResume(ctx, reason, "Watchdog paused during Setup Assistant: "+detail, detail); err != nil {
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

		img, meta, err := r.captureFull(ctx)
		if err != nil {
			if errors.Is(err, context.Canceled) || isPermissionDeniedError(err) ||
				strings.Contains(err.Error(), "session_paused") ||
				strings.Contains(err.Error(), "user_takeover") {
				return err
			}
			if resumed, wdErr := checkWatchdog(tel); wdErr != nil {
				return wdErr
			} else if resumed {
				continue
			}
			if strings.Contains(err.Error(), "vm_not_running") || strings.Contains(err.Error(), "confirmation_required") {
				if sErr := r.sleep(ctx, r.opts.PollInterval); sErr != nil {
					return sErr
				}
				continue
			}
			return err
		}
		if meta.Blank || vision.DetectAppleProgress(img) {
			if resumed, wdErr := checkWatchdog(tel); wdErr != nil {
				return wdErr
			} else if resumed {
				continue
			}
			if sErr := r.sleep(ctx, r.opts.PollInterval); sErr != nil {
				return sErr
			}
			continue
		}

		// Check if we already reached Desktop or Keyboard Setup Assistant.
		menuScan, err := r.locator.ScanROI(ctx, img, "menu_bar", nil)
		if err != nil {
			return err
		}
		modalScan, err := r.locator.ScanROI(ctx, img, "modal", nil)
		if err != nil {
			return err
		}
		if r.cfg.IsRecoveryOnly() {
			if vision.DetectDesktopReady(menuScan.Lines, modalScan.Text) {
				r.completeRecoveryOnly(ctx)
				return nil
			}
			if _, ok := r.rules.MatchScreen("desktop", map[string]string{"modal": modalScan.Text, "full": modalScan.Text}); ok {
				r.completeRecoveryOnly(ctx)
				return nil
			}
			titleScan, err := r.locator.ScanROI(ctx, img, "title_band", nil)
			if err != nil {
				return err
			}
			bodyScan, err := r.locator.ScanROI(ctx, img, "body", nil)
			if err != nil {
				return err
			}
			if isRecoveryOrTerminalScreen(menuScan.Text, titleScan.Text, bodyScan.Text) {
				if resumed, wdErr := checkWatchdog(tel); wdErr != nil {
					return wdErr
				} else if resumed {
					continue
				}
				if sErr := r.sleep(ctx, r.opts.PollInterval); sErr != nil {
					return sErr
				}
				continue
			}
			actionScan, _ := r.locator.ScanROI(ctx, img, "action_bar", nil)
			loginScan, _ := r.locator.ScanROI(ctx, img, "login_band", nil)
			isSetup := r.matchesSetupAssistant(menuScan, titleScan, bodyScan, modalScan, actionScan, loginScan)
			_, _, isLogin := r.detectLoginScreen(menuScan, titleScan, bodyScan, modalScan, loginScan)
			if isSetup || isLogin {
				r.completeRecoveryOnly(ctx)
				return nil
			}
			if resumed, wdErr := checkWatchdog(tel); wdErr != nil {
				return wdErr
			} else if resumed {
				continue
			}
			if sErr := r.sleep(ctx, r.opts.PollInterval); sErr != nil {
				return sErr
			}
			continue
		}
		if resumed, wdErr := checkWatchdog(tel); wdErr != nil {
			return wdErr
		} else if resumed {
			continue
		}
		if _, ok := r.rules.MatchScreen("desktop", map[string]string{"modal": modalScan.Text, "full": modalScan.Text}); ok {
			r.setState(ctx, StageDesktopReady, StatusRunning, "Closing Keyboard Setup Assistant", "")
			return nil
		}
		if vision.DetectDesktopReady(menuScan.Lines, modalScan.Text) {
			r.setState(ctx, StageDesktopReady, StatusRunning, "Verifying usable macOS desktop", "")
			return nil
		}

		titleScan, err := r.locator.ScanROI(ctx, img, "title_band", nil)
		if err != nil {
			return err
		}
		bodyScan, err := r.locator.ScanROI(ctx, img, "body", nil)
		if err != nil {
			return err
		}
		roiTexts := map[string]string{
			"menu_bar":   menuScan.Text,
			"modal":      modalScan.Text,
			"title_band": titleScan.Text,
			"body":       bodyScan.Text,
			"full":       strings.Join([]string{modalScan.Text, titleScan.Text, bodyScan.Text}, "\n"),
		}

		rule, matched := r.rules.MatchScreen("setup_assistant", roiTexts)
		if !matched {
			// Provisioned macOS lands directly on the macOS Login Screen (bottom login_band on Sonoma/Sequoia/Tahoe): unlock via TypeSecret.
			loginScan, _ := r.locator.ScanROI(ctx, img, "login_band", nil)
			if loginPt, confident, isLogin := r.detectLoginScreen(menuScan, titleScan, bodyScan, modalScan, loginScan); isLogin {
				unknownStreak = 0
				if err := r.tryUnlockLoginScreen(ctx, img, loginPt, confident, roiTexts["full"], &loginAttempts, &clockWakeAttempted); err != nil {
					return err
				}
				continue
			}
			if kw, danger := rules.DetectHighRiskKeyword(roiTexts["full"]); danger {
				return r.pauseAndWaitResume(ctx, "high_risk_unmatched:"+kw, "Paused on high-risk prompt ("+kw+"); complete manually then click Resume", roiTexts["full"])
			}
			unknownStreak++
			if unknownStreak >= 2 {
				unknownStreak = 0
				if err := r.pauseAndWaitResume(ctx, "unknown_setup_page", "Paused on unrecognized Setup Assistant screen; complete this step and click Resume", roiTexts["full"]); err != nil {
					return err
				}
			} else if err := r.sleep(ctx, r.opts.PollInterval); err != nil {
				return err
			}
			continue
		}
		unknownStreak = 0

		// High-risk keyword safety check when rule does not explicitly allow it.
		if !rule.AllowHighRisk {
			if kw, danger := rules.DetectHighRiskKeyword(roiTexts["full"]); danger {
				return r.pauseAndWaitResume(ctx, "high_risk_guard:"+kw, "Paused for safety ("+kw+") on "+rule.ID, roiTexts["full"])
			}
		}
		if rule.RequiresSLA && !r.cfg.SLAAccepted {
			return r.pauseAndWaitResume(ctx, "sla_not_accepted", "Apple SLA confirmation required before clicking Agree", roiTexts["full"])
		}

		if rule.ID == lastRuleID {
			sameRuleRetries++
			maxRetries := rule.Verify.MaxRetries
			if maxRetries <= 0 {
				maxRetries = 2
			}
			if sameRuleRetries > maxRetries {
				sameRuleRetries = 0
				if err := r.pauseAndWaitResume(ctx, "retry_limit:"+rule.ID, "Screen did not advance after retrying "+rule.ID+"; complete manually and click Resume", roiTexts["full"]); err != nil {
					return err
				}
				continue
			}
		} else {
			lastRuleID = rule.ID
			sameRuleRetries = 0
		}

		r.setState(ctx, StageSetupAssistant, StatusRunning, "Setup Assistant: "+rule.ID, "")
		if err := r.executeRuleActions(ctx, img, meta, rule, bodyScan); err != nil {
			return err
		}
		r.recordRule(rule.ID)
		if err := r.waitAfterRuleAction(ctx, img, rule); err != nil {
			return err
		}
	}
}

// waitAfterRuleAction sleeps PostActionWait and, when the rule declares a longer
// verify.wait_change_ms budget, waits for a visual frame change before letting
// the loop retry the same rule on slow transitions (e.g. create_account / terms).
func (r *Runner) waitAfterRuleAction(ctx context.Context, beforeImg image.Image, rule rules.Rule) error {
	if err := r.sleep(ctx, r.opts.PostActionWait); err != nil {
		return err
	}
	budget := time.Duration(rule.Verify.WaitChangeMS) * time.Millisecond
	if beforeImg == nil || budget <= r.opts.PostActionWait {
		return nil
	}
	step := r.opts.PostActionWait
	if step < 500*time.Millisecond {
		step = 500 * time.Millisecond
	}
	if step > 2*time.Second {
		step = 2 * time.Second
	}
	remaining := budget - r.opts.PostActionWait
	deadline := r.opts.NowFunc().Add(remaining)
	for {
		if err := r.waitIfPaused(ctx); err != nil {
			return err
		}
		nextImg, nextMeta, err := r.captureFull(ctx)
		if err != nil {
			if errors.Is(err, context.Canceled) || isPermissionDeniedError(err) ||
				strings.Contains(err.Error(), "vm_not_running") ||
				strings.Contains(err.Error(), "session_paused") ||
				strings.Contains(err.Error(), "user_takeover") {
				return err
			}
			return nil
		}
		if nextMeta.Blank || nextImg == nil || vision.FrameDiffRatio(beforeImg, nextImg) > 0.015 {
			return nil
		}
		rem := min(remaining, deadline.Sub(r.opts.NowFunc()))
		if rem <= 0 {
			return nil
		}
		if rem > step {
			rem = step
		}
		if err := r.sleep(ctx, rem); err != nil {
			return err
		}
		remaining -= rem
	}
}

func (r *Runner) executeRuleActions(ctx context.Context, img image.Image, meta hostclient.ScreenshotMeta, rule rules.Rule, bodyScan vision.ROIScan) error {
	for _, act := range rule.Actions {
		if err := r.waitIfPaused(ctx); err != nil {
			return err
		}
		switch act.Op {
		case "key":
			if err := r.host.KeyPress(ctx, r.cfg.VM, act.Key, act.Modifiers...); err != nil {
				return err
			}
		case "click_circle_or_key":
			b := img.Bounds()
			roi := vision.ResolveROI(act.ROI, b.Dx(), b.Dy(), nil)
			if pt, ok := vision.DetectCircularButton(img, roi); ok {
				if err := r.clickOnImage(ctx, img, pt); err != nil {
					return err
				}
			} else {
				k := act.FallbackKey
				if k == "" {
					k = "spc"
				}
				if err := r.host.KeyPress(ctx, r.cfg.VM, k); err != nil {
					return err
				}
			}
		case "click_ocr":
			scan, err := r.locator.ScanROI(ctx, img, act.ROI, nil)
			if err != nil {
				return err
			}
			_, pt, ok := rules.FindHit(scan.Lines, act.AnyOf, act.Fuzzy)
			if !ok {
				// Fallback to blue button scan in the same ROI.
				btns, _ := r.locator.ScanButtons(ctx, img, act.ROI)
				for _, b := range btns {
					for _, cand := range act.AnyOf {
						if rules.MatchPhrase(b.Text, cand, act.Fuzzy) {
							pt, ok = b.Center, true
							break
						}
					}
					if ok {
						break
					}
				}
			}
			if !ok {
				return r.pauseAndWaitResume(ctx, "control_not_found:"+rule.ID, "Target button not found on "+rule.ID, scan.Text)
			}
			if err := r.clickOnImage(ctx, img, pt); err != nil {
				return err
			}
		case "click_blue_button":
			btns, err := r.locator.ScanButtons(ctx, img, act.ROI)
			if err != nil {
				return err
			}
			var target image.Point
			found := false
			for _, b := range btns {
				if !b.Enabled {
					continue
				}
				for _, cand := range act.AnyOf {
					if rules.MatchPhrase(b.Text, cand, act.Fuzzy) {
						target, found = b.Center, true
						break
					}
				}
				if found {
					break
				}
			}
			if !found {
				scan, err := r.locator.ScanROI(ctx, img, act.ROI, nil)
				if err == nil {
					if _, pt, ok := rules.FindHit(scan.Lines, act.AnyOf, act.Fuzzy); ok {
						target, found = pt, true
					}
				}
			}
			if !found && len(btns) == 1 && btns[0].Enabled {
				target, found = btns[0].Center, true
			}
			if !found {
				return r.pauseAndWaitResume(ctx, "blue_button_not_found:"+rule.ID, "Primary button not ready on "+rule.ID, "")
			}
			if err := r.clickOnImage(ctx, img, target); err != nil {
				return err
			}
		case "ensure_checkbox":
			scan, err := r.locator.ScanROI(ctx, img, act.ROI, nil)
			if err != nil {
				return err
			}
			if ln, _, ok := rules.FindHit(scan.Lines, act.AnyOf, act.Fuzzy); ok {
				checked, _, boxPt := vision.ProbeCheckboxState(img, ln.Rect)
				want := false
				if act.WantChecked != nil {
					want = *act.WantChecked
				}
				if checked != want {
					if err := r.clickOnImage(ctx, img, boxPt); err != nil {
						return err
					}
				}
			}
		case "select_pref_ocr":
			cands := r.preferenceCandidates(act.PrefKey)
			if len(cands) > 0 {
				if _, pt, ok := rules.FindHit(bodyScan.Lines, cands, true); ok {
					if err := r.clickOnImage(ctx, img, pt); err != nil {
						return err
					}
				}
			}
		case "fill_account_form":
			if err := r.fillAccountForm(ctx, img, meta, bodyScan); err != nil {
				return err
			}
		case "pause_for_user":
			return r.pauseAndWaitResume(ctx, act.PauseReason, "Paused for user action on "+rule.ID, bodyScan.Text)
		}
	}
	return nil
}

func (r *Runner) preferenceCandidates(prefKey string) []string {
	switch prefKey {
	case "appearance":
		switch strings.ToLower(r.cfg.Appearance) {
		case "dark":
			return []string{"Dark", "深色"}
		case "light":
			return []string{"Light", "浅色", "淺色"}
		default:
			return []string{"Auto", "自动", "自動"}
		}
	case "age_range":
		return []string{"18 or older", "Adult", "18 岁及以上", "成年"}
	default:
		return nil
	}
}

// findFormFieldLabel prefers exact or short form-field label lines (e.g.
// "Password" / "密码:") over longer instructional sentences containing the word
// "password", preventing clicks on subtitle text that would leave a plaintext
// field focused before TypeSecret runs.
func findFormFieldLabel(lines []ocr.Line, labels []string) (ocr.Line, bool) {
	// Pass 1: exact normalized full-line match (strips trailing ":" / "：").
	for _, cand := range labels {
		want := rules.NormalizeText(cand)
		if want == "" {
			continue
		}
		for _, ln := range lines {
			if !ln.Rect.Empty() && rules.NormalizeText(ln.Text) == want {
				return ln, true
			}
		}
	}
	// Pass 2: short label line (<= 20 compact runes) matching candidate.
	for _, cand := range labels {
		for _, ln := range lines {
			if !ln.Rect.Empty() && compactRuneCount(ln.Text) <= 20 && rules.MatchPhrase(ln.Text, cand, true) {
				return ln, true
			}
		}
	}
	return ocr.Line{}, false
}

func (r *Runner) tryUnlockLoginScreen(ctx context.Context, img image.Image, loginPt image.Point, confident bool, fullText string, loginAttempts *int, clockWakeAttempted *bool) error {
	if !confident {
		// Clock-header-only frames can resemble screensavers or non-password overlays.
		// Never inject a secret blindly without an explicit password prompt or
		// confirmed user login chrome: send one harmless Shift key to wake the login
		// pill, and if still unconfirmed pause for the user.
		if !*clockWakeAttempted {
			*clockWakeAttempted = true
			if err := r.host.KeyPress(ctx, r.cfg.VM, "shift"); err != nil {
				return err
			}
			return r.sleep(ctx, r.opts.PostActionWait)
		}
		*clockWakeAttempted = false
		return r.pauseAndWaitResume(ctx, "login_screen_unconfirmed", "检测到锁屏时钟界面但未定位到密码输入框，请手动输入密码后点击继续", fullText)
	}
	*clockWakeAttempted = false
	*loginAttempts++
	if *loginAttempts > 3 {
		*loginAttempts = 0
		return r.pauseAndWaitResume(ctx, "login_unlock_failed", "macOS 登录界面未能自动解锁，手动输入密码后点击继续", fullText)
	}
	r.setState(ctx, StageSetupAssistant, StatusRunning, "Unlocking the macOS login screen with the saved credential", "")
	if loginPt != (image.Point{}) {
		if err := r.clickOnImage(ctx, img, loginPt); err != nil {
			return err
		}
		if err := r.sleep(ctx, r.opts.PostActionWait); err != nil {
			return err
		}
	}
	beforeImg, _, bErr := r.captureFull(ctx)
	if bErr != nil || beforeImg == nil {
		beforeImg = img
	}
	if _, err := r.host.TypeSecret(ctx, r.cfg.VM, r.cfg.SecretSetting); err != nil {
		return err
	}
	// Verify mask bullet pixels changed in the password field region before
	// pressing Return so we never submit or retry credentials into a non-password control.
	afterImg, _, aErr := r.captureFull(ctx)
	if aErr != nil || beforeImg == nil || afterImg == nil {
		if *loginAttempts > 0 {
			*loginAttempts--
		}
		return r.pauseAndWaitResume(ctx, "login_unlock_failed", "未能截取登录密码框输入反馈画面，请手动输入密码后点击继续", fullText)
	}
	b := afterImg.Bounds()
	maskROI := vision.ResolveROI("login_band", b.Dx(), b.Dy(), nil).Add(b.Min)
	if loginPt != (image.Point{}) {
		clickBox := image.Rect(loginPt.X-180, loginPt.Y-36, loginPt.X+180, loginPt.Y+44).Intersect(b)
		if !clickBox.Empty() {
			maskROI = maskROI.Union(clickBox)
		}
	}
	if !vision.DetectMaskDotsDelta(beforeImg, afterImg, maskROI) {
		*loginAttempts = 0
		return r.pauseAndWaitResume(ctx, "login_unlock_failed", "未检测到登录密码框输入反馈，请手动输入密码后点击继续", fullText)
	}
	if err := r.host.KeyPress(ctx, r.cfg.VM, "ret"); err != nil {
		return err
	}
	r.recordRule("provision.login_unlock")
	waitDur := r.opts.PostActionWait
	if waitDur < 3*time.Second {
		waitDur = 3 * time.Second
	}
	return r.sleep(ctx, waitDur)
}

func (r *Runner) fillAccountForm(ctx context.Context, img image.Image, _ hostclient.ScreenshotMeta, bodyScan vision.ROIScan) error {
	// 1. Full Name (non-secret ASCII via console.type).
	if ln, ok := findFormFieldLabel(bodyScan.Lines, []string{"Full Name", "全名"}); ok {
		if pt, _, found := vision.DetectInputFieldNearLabel(img, ln.Rect); found {
			if err := r.clickOnImage(ctx, img, pt); err != nil {
				return err
			}
			if err := r.host.KeyPress(ctx, r.cfg.VM, "a", "meta_l"); err != nil {
				return err
			}
			if _, err := r.host.TypeText(ctx, r.cfg.VM, r.cfg.FullName); err != nil {
				return err
			}
		}
	}
	// 2. Account Name (select-all + overwrite auto-filled shortname).
	if ln, ok := findFormFieldLabel(bodyScan.Lines, []string{"Account Name", "账户名称", "帳號名稱"}); ok {
		if pt, _, found := vision.DetectInputFieldNearLabel(img, ln.Rect); found {
			if err := r.clickOnImage(ctx, img, pt); err != nil {
				return err
			}
			if err := r.host.KeyPress(ctx, r.cfg.VM, "a", "meta_l"); err != nil {
				return err
			}
			if _, err := r.host.TypeText(ctx, r.cfg.VM, r.cfg.AccountName); err != nil {
				return err
			}
		}
	}
	// 3. Password & Verify strictly via host/console.typeSecret (never OCR password fields).
	passwordFieldsFilled := 0
	for _, labels := range [][]string{
		{"Password", "密码", "密碼"},
		{"Verify", "验证", "驗證"},
	} {
		ln, ok := findFormFieldLabel(bodyScan.Lines, labels)
		if !ok {
			return r.pauseAndWaitResume(ctx, "account_form_incomplete", "Could not locate Password and Verify fields safely; fill the account form manually and click Resume", bodyScan.Text)
		}
		pt, fieldRect, found := vision.DetectInputFieldNearLabel(img, ln.Rect)
		if !found {
			return r.pauseAndWaitResume(ctx, "account_form_incomplete", "Could not confirm Password/Verify input box next to label; fill the account form manually and click Resume", bodyScan.Text)
		}
		beforeImg, _, _ := r.captureFull(ctx)
		if beforeImg == nil {
			beforeImg = img
		}
		if err := r.clickOnImage(ctx, img, pt); err != nil {
			return err
		}
		if err := r.host.KeyPress(ctx, r.cfg.VM, "a", "meta_l"); err != nil {
			return err
		}
		if _, err := r.host.TypeSecret(ctx, r.cfg.VM, r.cfg.SecretSetting); err != nil {
			return err
		}
		// Verify bullet mask delta without ever sending password box to OCR.
		afterImg, _, aErr := r.captureFull(ctx)
		if aErr != nil || afterImg == nil || !vision.DetectMaskDotsDelta(beforeImg, afterImg, fieldRect) {
			return r.pauseAndWaitResume(ctx, "account_form_incomplete", "Could not verify password bullet input in Password/Verify field; fill the account form manually and click Resume", bodyScan.Text)
		}
		passwordFieldsFilled++
	}
	if passwordFieldsFilled < 2 {
		return r.pauseAndWaitResume(ctx, "account_form_incomplete", "Could not locate Password and Verify fields safely; fill the account form manually and click Resume", bodyScan.Text)
	}
	return nil
}
