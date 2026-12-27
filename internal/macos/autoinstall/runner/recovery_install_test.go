package runner

import (
	"context"
	"image"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/macos/autoinstall/ocr"
	"github.com/Nwflower/reims-go/internal/macos/autoinstall/rules"
	"github.com/Nwflower/reims-go/internal/macos/autoinstall/vision"
	"github.com/Nwflower/reims-go/pkg/pluginsdk"
)

func TestReplayCapturedRecoveryScreenshot(t *testing.T) {
	imgPath := strings.TrimSpace(os.Getenv("REIMS_REPLAY_IMAGE"))
	if imgPath == "" {
		t.Skip("set REIMS_REPLAY_IMAGE to replay a real captured Recovery frame")
	}
	f, err := os.Open(imgPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	cropTop, _ := strconv.Atoi(strings.TrimSpace(os.Getenv("REIMS_REPLAY_CROP_TOP")))
	if cropTop > 0 {
		b := img.Bounds()
		img = vision.Crop(img, image.Rect(0, cropTop, b.Dx(), b.Dy()))
	}
	langs, _, err := ocr.ListWinOCRLanguages()
	if err != nil || len(langs) == 0 {
		t.Skip("WinRT OCR unavailable")
	}
	eng, err := ocr.NewWinOCREngine(langs[0])
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	loc := vision.NewLocalLocator(eng)
	b := img.Bounds()
	menuScan, err := loc.ScanROI(context.Background(), img, "menu_bar", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Frame=%dx%d menu_bar ROI=%v text=%q", b.Dx(), b.Dy(), menuScan.ROI, menuScan.Text)
	for _, ln := range menuScan.Lines {
		t.Logf("  line=%q rect=%v words=%+v", ln.Text, ln.Rect, ln.Words)
	}
	_, pt, ok := rules.FindHit(menuScan.Lines, []string{"Utilities", "实用工具", "工具程式", "ユーティリティ"}, true)
	t.Logf("FindHit(实用工具): ok=%v pt=%v (pct=%.2f%%, %.2f%%)", ok, pt, float64(pt.X)*100/float64(b.Dx()), float64(pt.Y)*100/float64(b.Dy()))
	if !ok {
		t.Fatalf("failed to locate 实用工具 in menu_bar text=%q", menuScan.Text)
	}
}

func TestDualSignalProvisionReadyAndLoginUnlockFlow(t *testing.T) {
	dataDir := t.TempDir()
	eng, err := rules.LoadEngine(dataDir)
	if err != nil {
		t.Fatal(err)
	}

	// Pre-seed checkpoint at Stage 3 (after Recovery Terminal launched install.sh).
	vmKey := "builtin.driver.reims-macos::tahoe-prov"
	cfg := RunConfig{
		VM:               vmKey,
		GuestLang:        "zh-Hans:0",
		FullName:         "Reims User",
		AccountName:      "reims",
		SecretSetting:    "account_password",
		Appearance:       "dark",
		SLAAccepted:      true,
		HasProvisionDisk: true,
	}
	if err := saveCheckpoint(dataDir, Checkpoint{
		Version:   1,
		VM:        vmKey,
		Stage:     StageInstallWait,
		Status:    StatusRunning,
		Config:    cfg,
		StartedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	mh := &mockHost{
		telemetry: pluginsdk.VMTelemetry{
			State: "running",
			Phase: "installer",
			BootMilestones: []pluginsdk.TelemetryMilestone{
				{Key: "serial:provision_ready", Count: 1},
			},
		},
		screens: []mockScreen{
			// 0: Still blank while serial:provision_ready already arrived -> Stage 3 exits via zero-OCR!
			{blank: true},
			// 1: Post-finish_install reboot landed directly on macOS Login Screen.
			{
				advanceOnlyAtBottom: true,
				rois: map[string]vision.ROIScan{
					"body": {
						Text: "Reims User\n输入密码",
						Lines: []ocr.Line{
							{Text: "Reims User", Rect: image.Rect(560, 340, 720, 380)},
							{Text: "输入密码", Rect: image.Rect(560, 410, 720, 445)},
						},
					},
				},
			},
			// 2: Desktop reached immediately after DPAPI TypeSecret + Return (no Setup Assistant!).
			{
				rois: map[string]vision.ROIScan{
					"menu_bar": scanText("访达 文件 编辑 显示 前往 窗口 帮助 14:25", image.Rect(10, 4, 1260, 28)),
				},
			},
		},
	}

	r, err := New(mh, &mockLocator{host: mh}, eng, dataDir, cfg, Options{
		PollInterval:   time.Millisecond,
		Stage3Interval: time.Millisecond,
		PostActionWait: time.Millisecond,
		SleepFunc:      noDelay,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r.Start(ctx)
	r.Wait()

	st := r.Status()
	if st.Status != StatusCompleted || st.Stage != StageDesktopReady {
		t.Fatalf("unexpected final status: %+v", st)
	}
	if mh.finishInstall != 1 || mh.restarts != 1 {
		t.Fatalf("expected finishInstall=1 restarts=1, got %d / %d", mh.finishInstall, mh.restarts)
	}
	if len(mh.typedSecrets) != 1 || mh.typedSecrets[0] != "account_password" {
		t.Fatalf("expected exactly 1 DPAPI TypeSecret login unlock, got %v", mh.typedSecrets)
	}
	hasSerialRule, hasLoginRule := false, false
	for _, id := range st.MatchedRules {
		if id == "provision.serial_ready" {
			hasSerialRule = true
		}
		if id == "provision.login_unlock" {
			hasLoginRule = true
		}
	}
	if !hasSerialRule || !hasLoginRule {
		t.Fatalf("expected provision.serial_ready & provision.login_unlock in %v", st.MatchedRules)
	}
}

func TestTerminalInstallFailure(t *testing.T) {
	for _, tc := range []struct{ output, reason string }{
		{"Error Domain=com.apple.OSInstallerSetup.error Code = 207", "offline_internet_required"},
		{"需 要 互 联 网 连 接 才 能 安 装 macOS", "offline_internet_required"},
		{"An Internet connection is required to install macOS.", "offline_internet_required"},
		{"Prepare for recovery failed with error code: 123\n-bash-3.2#", "startosinstall_failed"},
		{"REIMS_STARTOSINSTALL_FAILED: exit 1", "startosinstall_failed"},
		{"Code=2070", ""},
		{"Passcode 207", ""},
		{"REIMS_INSTALLPKG_UNSUPPORTED: falling back to plain startosinstall...", ""},
		{"Code=207\n-bash-3.2# sh /Volumes/REIMSHELP/install.sh\nExtracting...", ""},
		{"Code=207\nPreparing: 104.9%", ""},
		{"Preparing: 87.5%\nREIMS_STARTOSINSTALL_FAILED: exit 7", "startosinstall_failed"},
	} {
		if got, _ := terminalInstallFailure(tc.output); got != tc.reason {
			t.Errorf("%q: got %q, want %q", tc.output, got, tc.reason)
		}
	}
}

type cancelOnPauseHost struct {
	*mockHost
	cancel context.CancelFunc
}

func (h cancelOnPauseHost) Notify(context.Context, string, string) error {
	h.cancel()
	return nil
}

func TestCode207PausesBeforeProgressAndDuringInstallWait(t *testing.T) {
	const output = "Extracting Install macOS app onto /Volumes/Macintosh HD...\n" +
		"Error Domain=com.apple.OSInstallerSetup.error Code=207\nREIMS_INSTALLPKG_UNSUPPORTED\n" +
		"Starting Install macOS Tahoe.app\nCode=207\n-bash-3.2#"
	for _, stage := range []string{StageOfflineTerminal, StageInstallWait} {
		t.Run(stage, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			mh := &mockHost{screens: []mockScreen{{rois: map[string]vision.ROIScan{
				"menu_bar": {Text: "Terminal Shell"},
				"body":     {Text: "Extracting..."},
				"terminal": {Text: output},
			}}}}
			cfg := RunConfig{VM: "builtin.driver.reims-macos:offline", Mode: ModeRecoveryOnly, SLAAccepted: true}
			r, err := New(cancelOnPauseHost{mh, cancel}, &mockLocator{host: mh}, nil, t.TempDir(), cfg, Options{})
			if err != nil {
				t.Fatal(err)
			}
			wd := NewWatchdog(WatchdogConfig{}, time.Now())
			if stage == StageOfflineTerminal {
				_ = r.stepOfflineTerminal(ctx, wd)
			} else {
				_ = r.stepInstallWait(ctx, wd)
			}
			st := r.Status()
			if st.Status != StatusPausedForUser || st.PauseReason != "offline_internet_required" ||
				!strings.Contains(st.Message, "NAT") || !strings.Contains(st.Message, "207") ||
				mh.screenshotCalls != 1 || len(mh.typedTexts) != 0 || mh.finishInstall != 0 {
				t.Fatalf("expected immediate actionable pause without input, got %+v", st)
			}
		})
	}
}

func TestSetupAssistantInternetTextDoesNotPauseAsCode207(t *testing.T) {
	eng, err := rules.LoadEngine(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mh := &mockHost{screens: []mockScreen{{rois: map[string]vision.ROIScan{
		"title_band": scanText("选择国家或地区", image.Rect(300, 120, 900, 180)),
		"body":       scanText("需要互联网连接才能安装 macOS / An internet connection is required to install macOS", image.Rect(200, 200, 1000, 300)),
	}}}}
	cfg := RunConfig{VM: "builtin.driver.reims-macos:offline", Mode: ModeRecoveryOnly, SLAAccepted: true}
	r, err := New(mh, &mockLocator{host: mh}, eng, t.TempDir(), cfg, Options{
		PollInterval:   time.Millisecond,
		Stage3Interval: time.Millisecond,
		PostActionWait: time.Millisecond,
		SleepFunc:      noDelay,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := r.stepInstallWait(ctx, NewWatchdog(WatchdogConfig{}, time.Now())); err != nil {
		t.Fatalf("stepInstallWait returned error: %v", err)
	}
	st := r.Status()
	if st.Stage != StageFinishInstall || st.PauseReason != "" {
		t.Fatalf("expected Setup Assistant to advance to StageFinishInstall without Code 207 pause, got %+v", st)
	}
}

func TestInstallPkgUnsupportedFallbackFlow(t *testing.T) {
	dataDir := t.TempDir()
	eng, err := rules.LoadEngine(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	vmKey := "builtin.driver.reims-macos::tahoe-fallback"
	cfg := RunConfig{
		VM:               vmKey,
		GuestLang:        "zh-Hans:0",
		FullName:         "Reims User",
		AccountName:      "reims",
		SecretSetting:    "account_password",
		SLAAccepted:      true,
		HasProvisionDisk: true,
	}
	if err := saveCheckpoint(dataDir, Checkpoint{
		Version:   1,
		VM:        vmKey,
		Stage:     StageOfflineTerminal,
		Status:    StatusRunning,
		Config:    cfg,
		StartedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	mh := &mockHost{
		telemetry: pluginsdk.VMTelemetry{State: "running", Phase: "installer", DiskDeltaBytes: 4 << 20, CPUPercent: 35},
		screens: []mockScreen{
			// 0: Terminal already foreground showing startosinstall rejected --installpackage and fell back cleanly.
			{
				advanceOnScan: true,
				rois: map[string]vision.ROIScan{
					"menu_bar": scanText("终端 Shell 编辑", image.Rect(40, 4, 240, 26)),
					"terminal": scanText("REIMS_INSTALLPKG_UNSUPPORTED\nFalling back to plain startosinstall...\nPreparing to run macOS Installer", image.Rect(40, 80, 900, 260)),
				},
			},
			// 1: Stage 3 falls back to Setup Assistant OCR detection -> Stage 4 finish_install + restart.
			{
				rois: map[string]vision.ROIScan{
					"title_band": scanText("选择国家或地区", image.Rect(300, 120, 900, 180)),
				},
			},
			// 2: Post-restart desktop ready (short-circuit test end).
			{
				rois: map[string]vision.ROIScan{
					"menu_bar": scanText("Finder File Edit View Go Window Help 14:25", image.Rect(10, 4, 1260, 28)),
				},
			},
		},
	}

	r, err := New(mh, &mockLocator{host: mh}, eng, dataDir, cfg, Options{
		PollInterval:   time.Millisecond,
		Stage3Interval: time.Millisecond,
		PostActionWait: time.Millisecond,
		SleepFunc:      noDelay,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r.Start(ctx)
	r.Wait()

	st := r.Status()
	if st.Status != StatusCompleted {
		t.Fatalf("expected fallback run to complete, got %+v", st)
	}
	cp, ok := LoadCheckpoint(dataDir, vmKey)
	if !ok || !cp.ProvisionFallbackNeeded {
		t.Fatalf("expected ProvisionFallbackNeeded=true in checkpoint, got ok=%v cp=%+v", ok, cp)
	}
}

func TestRecoveryOnlyHotkeyAndLockPolicyFlow(t *testing.T) {
	dataDir := t.TempDir()
	eng, err := rules.LoadEngine(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	mh := &mockHost{
		telemetry: pluginsdk.VMTelemetry{State: "running", Phase: "installer", DiskBytes: 4 << 30, DiskDeltaBytes: 10 << 20, CPUPercent: 45},
		screens: []mockScreen{
			{blank: true},
			// 1: Recovery language selector -> Return
			{rois: map[string]vision.ROIScan{"body": scanText("以简体中文作为主要语言", image.Rect(300, 200, 900, 260))}},
			// 2: Recovery main -> Shift+Cmd+T opens Terminal
			{rois: map[string]vision.ROIScan{
				"menu_bar": scanText("实用工具", image.Rect(200, 4, 280, 28)),
				"body":     scanText("重新安装 macOS", image.Rect(400, 250, 800, 310)),
			}},
			// 3: Terminal ready -> types install.sh
			{rois: map[string]vision.ROIScan{
				"menu_bar": scanText("终端 Shell 编辑", image.Rect(40, 4, 260, 28)),
				"terminal": scanText("-bash-3.2#", image.Rect(100, 100, 400, 140)),
			}},
			// 4: install.sh running -> Stage 3
			{advanceOnScan: true, rois: map[string]vision.ROIScan{"terminal": scanText("Using target volume Macintosh HD\nPreparing to run macOS Installer", image.Rect(100, 100, 900, 240))}},
			// 5: Stage 3 reboot -> Apple progress -> Setup Assistant -> Stage 4 finish_install + restart
			{vmStopped: true},
			{appleProg: true},
			{rois: map[string]vision.ROIScan{"title_band": scanText("选择国家或地区", image.Rect(300, 120, 900, 180))}},
			// 8: Post-restart Setup Assistant -> recovery_only completes immediately!
			{rois: map[string]vision.ROIScan{"title_band": scanText("选择国家或地区", image.Rect(300, 120, 900, 180))}},
		},
	}

	r, err := New(mh, &mockLocator{host: mh}, eng, dataDir, RunConfig{
		VM:          "builtin.driver.reims-macos::tahoe-recovery-only",
		Mode:        ModeRecoveryOnly,
		GuestLang:   "zh-Hans:0",
		SLAAccepted: true,
	}, Options{SleepFunc: noDelay})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r.Start(ctx)
	r.Wait()

	st := r.Status()
	if st.Status != StatusCompleted || st.Stage != StageDesktopReady {
		t.Fatalf("expected recovery_only completed, got %+v", st)
	}
	if mh.beginPolicy != "lock" {
		t.Fatalf("expected TakeoverPolicy=lock, got %q", mh.beginPolicy)
	}
	if !mh.sessionBegan || !mh.sessionEnded {
		t.Fatalf("expected session began & ended, got began=%v ended=%v", mh.sessionBegan, mh.sessionEnded)
	}
	if mh.finishInstall != 1 || mh.restarts != 1 {
		t.Fatalf("expected finishInstall=1 restarts=1, got %d / %d", mh.finishInstall, mh.restarts)
	}
	if len(mh.typedSecrets) != 0 {
		t.Fatalf("recovery_only must never call TypeSecret, got %v", mh.typedSecrets)
	}
	foundHotkey := false
	for _, k := range mh.keys {
		if k == "shift+meta_l+t" {
			foundHotkey = true
		}
	}
	if !foundHotkey {
		t.Fatalf("expected shift+meta_l+t hotkey, got keys=%v", mh.keys)
	}
	hasBootRule := false
	for _, id := range st.MatchedRules {
		if id == "recovery_only.system_booted" {
			hasBootRule = true
		}
	}
	if !hasBootRule {
		t.Fatalf("expected recovery_only.system_booted in matched rules %v", st.MatchedRules)
	}
}

func TestRecoveryHotkeyFallsBackToUtilitiesMenu(t *testing.T) {
	dataDir := t.TempDir()
	eng, err := rules.LoadEngine(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	mh := &mockHost{
		ignoreHotkey: true,
		telemetry:    pluginsdk.VMTelemetry{State: "running", Phase: "installer", DiskDeltaBytes: 10 << 20, CPUPercent: 40},
		screens: []mockScreen{
			// 0: Recovery main -> Shift+Cmd+T ignored -> clicks Utilities
			{rois: map[string]vision.ROIScan{
				"menu_bar": scanText("实用工具", image.Rect(200, 4, 280, 28)),
				"body":     scanText("重新安装 macOS", image.Rect(400, 250, 800, 310)),
			}},
			// 1: Utilities dropdown -> clicks Terminal
			{rois: map[string]vision.ROIScan{
				"menu_dropdown": scanText("终端", image.Rect(200, 90, 320, 120)),
			}},
			// 2: Terminal open -> types install.sh
			{rois: map[string]vision.ROIScan{
				"menu_bar": scanText("终端 Shell 编辑", image.Rect(40, 4, 260, 28)),
				"terminal": scanText("-bash-3.2#", image.Rect(100, 100, 400, 140)),
			}},
			// 3: install.sh running -> Stage 3
			{advanceOnScan: true, rois: map[string]vision.ROIScan{"terminal": scanText("startosinstall running", image.Rect(100, 100, 900, 240))}},
			// 4: Stage 3 -> Setup Assistant -> Stage 4 finish_install + restart
			{rois: map[string]vision.ROIScan{"title_band": scanText("选择国家或地区", image.Rect(300, 120, 900, 180))}},
			// 5: Post-restart Setup Assistant -> complete
			{rois: map[string]vision.ROIScan{"title_band": scanText("选择国家或地区", image.Rect(300, 120, 900, 180))}},
		},
	}

	r, err := New(mh, &mockLocator{host: mh}, eng, dataDir, RunConfig{
		VM:          "builtin.driver.reims-macos::tahoe-fallback-menu",
		Mode:        ModeRecoveryOnly,
		GuestLang:   "zh-Hans:0",
		SLAAccepted: true,
	}, Options{SleepFunc: noDelay})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r.Start(ctx)
	r.Wait()

	st := r.Status()
	if st.Status != StatusCompleted {
		t.Fatalf("expected fallback flow to complete, got %+v", st)
	}
	hasFallbackRule := false
	for _, id := range st.MatchedRules {
		if id == "recovery.open_terminal_menu_fallback" {
			hasFallbackRule = true
		}
	}
	if !hasFallbackRule {
		t.Fatalf("expected recovery.open_terminal_menu_fallback in %v", st.MatchedRules)
	}
}

func TestRecoveryOnlyExitsAtCountryRegionWithNoisyTitleBandAndFallback(t *testing.T) {
	dataDir := t.TempDir()
	eng, err := rules.LoadEngine(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	vmKey := "builtin.driver.reims-macos::tahoe-country-exit"
	cfg := RunConfig{
		VM:          vmKey,
		Mode:        ModeRecoveryOnly,
		GuestLang:   "zh-Hans:0",
		SLAAccepted: true,
	}
	if err := saveCheckpoint(dataDir, Checkpoint{
		Version:   1,
		VM:        vmKey,
		Stage:     StageInstallWait,
		Status:    StatusRunning,
		Config:    cfg,
		StartedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	mh := &mockHost{
		telemetry: pluginsdk.VMTelemetry{State: "running", Phase: "installer", DiskBytes: 12 << 30, CPUPercent: 15},
		screens: []mockScreen{
			// 0: Stage 3 lands on "选择国家或地区" where title_band only picked up "<" back icon,
			//    and body carries the heading + country list (exact Sequoia/Tahoe Setup Assistant layout).
			{rois: map[string]vision.ROIScan{
				"menu_bar":   scanText("ABC 下午 11:55", image.Rect(900, 4, 1260, 26)),
				"title_band": scanText("<", image.Rect(300, 140, 320, 160)),
				"body":       scanText("选择国家或地区\n阿尔巴尼亚\n阿尔及利亚\n阿富汗", image.Rect(360, 220, 760, 480)),
				"login_band": scanText("按下 Command-Option-F5 来查看辅助功能选项", image.Rect(400, 580, 880, 620)),
			}},
			// 1: Post-restart Stage 5 lands on Setup Assistant again (matched even via VoiceOver/country fallback) -> exits immediately!
			{rois: map[string]vision.ROIScan{
				"menu_bar":   scanText("ABC 下午 11:56", image.Rect(900, 4, 1260, 26)),
				"body":       scanText("阿尔巴尼亚\n阿尔及利亚\n阿富汗", image.Rect(360, 240, 760, 480)),
				"login_band": scanText("按下 escape 键以听取如何通过旁白设置您的 Mac", image.Rect(400, 580, 880, 620)),
			}},
		},
	}

	r, err := New(mh, &mockLocator{host: mh}, eng, dataDir, cfg, Options{SleepFunc: noDelay})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r.Start(ctx)
	r.Wait()

	st := r.Status()
	if st.Status != StatusCompleted || st.Stage != StageDesktopReady {
		t.Fatalf("expected recovery_only to exit completed at Setup Assistant, got %+v", st)
	}
	if mh.finishInstall != 1 || mh.restarts != 1 {
		t.Fatalf("expected finishInstall=1 restarts=1, got %d / %d", mh.finishInstall, mh.restarts)
	}
	if mh.screenshotCalls != 3 {
		t.Fatalf("got %d captures, want two confirmations before restart and one after", mh.screenshotCalls)
	}
	if len(mh.clicks) != 0 || len(mh.keys) != 0 || len(mh.typedTexts) != 0 || len(mh.typedSecrets) != 0 {
		t.Fatalf("recovery_only must not interact with Setup Assistant: clicks=%v keys=%v texts=%v secrets=%v",
			mh.clicks, mh.keys, mh.typedTexts, mh.typedSecrets)
	}

	sawWaitRebootStage := false
	sawCompletedUpdate := false
	for _, upd := range mh.sessionUpdates {
		if upd.Stage == "stage5_wait_reboot" {
			sawWaitRebootStage = true
		}
		if upd.Stage == StageSetupAssistant {
			t.Fatalf("recovery_only should report stage5_wait_reboot instead of stage5_setup_assistant to host HUD")
		}
		if upd.Status == StatusCompleted {
			sawCompletedUpdate = true
		}
	}
	if !sawWaitRebootStage {
		t.Fatalf("expected stage5_wait_reboot host session update in recovery_only mode, got %+v", mh.sessionUpdates)
	}
	if !sawCompletedUpdate || !mh.sessionEnded {
		t.Fatalf("expected completed session update before session end, got completedUpdate=%v ended=%v", sawCompletedUpdate, mh.sessionEnded)
	}
}

func TestRecoveryOnlySkipsRedundantRestartWhenAlreadyInNormalPhase(t *testing.T) {
	dataDir := t.TempDir()
	eng, err := rules.LoadEngine(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	vmKey := "builtin.driver.reims-macos::already-normal"
	cfg := RunConfig{
		VM:          vmKey,
		Mode:        ModeRecoveryOnly,
		GuestLang:   "zh-Hans:0",
		SLAAccepted: true,
	}
	if err := saveCheckpoint(dataDir, Checkpoint{
		Version:   1,
		VM:        vmKey,
		Stage:     StageInstallWait,
		Status:    StatusRunning,
		Config:    cfg,
		StartedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	mh := &mockHost{
		telemetry: pluginsdk.VMTelemetry{State: "running", Phase: "normal"},
		finishResp: map[string]any{
			"ok":                true,
			"running":           true,
			"installer_ejected": false,
			"network_enabled":   false,
			"upgraded_nvme":     false,
			"recovery_pending":  false,
			"helper_stripped":   false,
		},
		screens: []mockScreen{
			{rois: map[string]vision.ROIScan{
				"title_band": scanText("选择国家或地区", image.Rect(300, 210, 760, 250)),
			}},
		},
	}

	r, err := New(mh, &mockLocator{host: mh}, eng, dataDir, cfg, Options{SleepFunc: noDelay})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r.Start(ctx)
	r.Wait()

	if st := r.Status(); st.Status != StatusCompleted {
		t.Fatalf("expected immediate completion in normal phase, got %+v", st)
	}
	if mh.finishInstall != 1 || mh.restarts != 0 {
		t.Fatalf("expected finishInstall=1 and restarts=0 when already normal with no changes, got %d / %d", mh.finishInstall, mh.restarts)
	}
}

func TestOfflineTerminalRequiresShellPromptBeforeTyping(t *testing.T) {
	eng, err := rules.LoadEngine(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mh := &mockHost{
		screens: []mockScreen{
			// Recovery main screen -> runner presses Shift+Cmd+T.
			{rois: map[string]vision.ROIScan{
				"menu_bar": scanText("实用工具", image.Rect(200, 4, 280, 28)),
				"body":     scanText("重新安装 macOS", image.Rect(400, 250, 800, 310)),
			}},
			// Menu bar switches to Terminal, but terminal ROI has NO shell prompt yet.
			{rois: map[string]vision.ROIScan{
				"menu_bar": scanText("终端 Shell 编辑", image.Rect(40, 4, 260, 28)),
				"terminal": scanText("", image.Rect(100, 100, 400, 140)),
			}},
		},
	}
	cfg := RunConfig{
		VM: "builtin.driver.reims-macos:term-guard", Mode: ModeRecoveryOnly,
		GuestLang: "zh-Hans:0", SLAAccepted: true,
	}
	r, err := New(mh, &mockLocator{host: mh}, eng, t.TempDir(), cfg, Options{SleepFunc: noDelay})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for i := 0; i < 100; i++ {
			if r.Status().Status == StatusPausedForUser {
				cancel()
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		cancel()
	}()
	_ = r.stepOfflineTerminal(ctx, NewWatchdog(WatchdogConfig{}, time.Now()))
	if mh.screenshotCalls != 7 {
		t.Fatalf("got %d captures, want Recovery plus two rounds of three prompt checks", mh.screenshotCalls)
	}
	if len(mh.typedTexts) != 0 {
		t.Fatalf("must NOT inject install.sh before shell prompt is confirmed, got typedTexts=%v", mh.typedTexts)
	}
	if st := r.Status(); st.Status != StatusPausedForUser || st.PauseReason != "terminal_not_ready" {
		t.Fatalf("expected terminal_not_ready pause, got %+v", st)
	}
}

func TestTerminalPromptRecognizesSh32AndBoundsUnreadyForegroundLoop(t *testing.T) {
	for _, prompt := range []string{"-sh-3.2# ", "sh-3.2# ", "-zsh", "root#"} {
		if !terminalLooksReady(prompt) {
			t.Fatalf("terminalLooksReady(%q) = false, want true", prompt)
		}
	}
	eng, err := rules.LoadEngine(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mh := &mockHost{
		screens: []mockScreen{{
			rois: map[string]vision.ROIScan{
				"menu_bar": scanText("Terminal Shell Edit", image.Rect(40, 4, 260, 28)),
				"terminal": scanText("", image.Rect(100, 100, 400, 140)),
			},
		}},
	}
	cfg := RunConfig{
		VM: "builtin.driver.reims-macos:term-fg-bound", Mode: ModeRecoveryOnly,
		GuestLang: "zh-Hans:0", SLAAccepted: true,
	}
	r, err := New(mh, &mockLocator{host: mh}, eng, t.TempDir(), cfg, Options{SleepFunc: noDelay})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for i := 0; i < 100; i++ {
			if r.Status().Status == StatusPausedForUser {
				cancel()
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		cancel()
	}()
	wd := NewWatchdog(WatchdogConfig{}, time.Now())
	for i := 1; i <= 3; i++ {
		if err := r.stepOfflineTerminal(ctx, wd); err != nil || r.Status().Status != StatusRunning {
			t.Fatalf("poll %d: status=%+v err=%v", i, r.Status(), err)
		}
	}
	_ = r.stepOfflineTerminal(ctx, wd)
	if st := r.Status(); st.Status != StatusPausedForUser || st.PauseReason != "terminal_not_ready" {
		t.Fatalf("expected foreground Terminal without prompt to pause with terminal_not_ready, got %+v", st)
	}
}

func TestStepOfflineTerminalMissingREIMSHELPPausesWithClearReason(t *testing.T) {
	eng, err := rules.LoadEngine(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mh := &mockHost{
		screens: []mockScreen{{
			rois: map[string]vision.ROIScan{
				"menu_bar": scanText("终端 Shell 编辑", image.Rect(40, 4, 260, 28)),
				"terminal": scanText("-bash-3.2# sh /Volumes/REIMSHELP/install.sh\nsh: /Volumes/REIMSHELP/install.sh: No such file or directory\n-bash-3.2#", image.Rect(100, 100, 600, 220)),
			},
		}},
	}
	cfg := RunConfig{
		VM: "builtin.driver.reims-macos:missing-reimshelp", Mode: ModeRecoveryOnly,
		GuestLang: "zh-Hans:0", SLAAccepted: true,
	}
	r, err := New(mh, &mockLocator{host: mh}, eng, t.TempDir(), cfg, Options{SleepFunc: noDelay})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for i := 0; i < 100; i++ {
			if r.Status().Status == StatusPausedForUser {
				cancel()
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		cancel()
	}()
	_ = r.stepOfflineTerminal(ctx, NewWatchdog(WatchdogConfig{}, time.Now()))
	st := r.Status()
	if st.Status != StatusPausedForUser || st.PauseReason != "offline_helper_missing" {
		t.Fatalf("expected offline_helper_missing pause, got %+v", st)
	}
	if !strings.Contains(st.Message, "REIMSHELP") || !strings.Contains(st.Message, ".dmg") {
		t.Fatalf("expected actionable REIMSHELP/.dmg pause message, got %q", st.Message)
	}
}
