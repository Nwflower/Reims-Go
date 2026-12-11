package runner

import (
	"context"
	"errors"
	"image"
	"image/color"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/macos/autoinstall/hostclient"
	"github.com/Nwflower/reims-go/internal/macos/autoinstall/ocr"
	"github.com/Nwflower/reims-go/internal/macos/autoinstall/rules"
	"github.com/Nwflower/reims-go/internal/macos/autoinstall/vision"
	"github.com/Nwflower/reims-go/pkg/pluginsdk"
)

func TestReplayCapturedLoginScreenshot(t *testing.T) {
	imgPath := strings.TrimSpace(os.Getenv("REIMS_REPLAY_LOGIN_IMAGE"))
	if imgPath == "" {
		t.Skip("set REIMS_REPLAY_LOGIN_IMAGE to replay a real captured macOS login screen")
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
	r := &Runner{locator: loc, cfg: RunConfig{FullName: "test", AccountName: "test"}}
	menuScan, _ := loc.ScanROI(context.Background(), img, "menu_bar", nil)
	titleScan, _ := loc.ScanROI(context.Background(), img, "title_band", nil)
	bodyScan, _ := loc.ScanROI(context.Background(), img, "body", nil)
	modalScan, _ := loc.ScanROI(context.Background(), img, "modal", nil)
	loginScan, _ := loc.ScanROI(context.Background(), img, "login_band", nil)
	t.Logf("menu_bar=%q title_band=%q body=%q login_band=%q", menuScan.Text, titleScan.Text, bodyScan.Text, loginScan.Text)
	pt, confident, ok := r.detectLoginScreen(menuScan, titleScan, bodyScan, modalScan, loginScan)
	t.Logf("detectLoginScreen: ok=%v confident=%v pt=%v", ok, confident, pt)
	if !ok {
		t.Fatalf("failed to detect macOS login screen from title_band=%q login_band=%q", titleScan.Text, loginScan.Text)
	}
}

func TestLooksLikeMacOSLockClockHeader(t *testing.T) {
	for _, tc := range []struct {
		name              string
		menu, title, body string
		want              bool
	}{
		{"tahoe zh-Hans lock clock", "", "12 月 3 日 周 四 7 ： 12", "", true},
		{"tahoe en-US lock clock", "", "Thursday, December 3\n7:12", "", true},
		{"desktop menu bar rejected", "Finder File Edit View 14:25", "12 月 3 日 周 四 7 ： 12", "", false},
		{"recovery utilities rejected", "恢复 文件 编辑 实用工具 窗口", "12 月 3 日 7:12", "重新安装 macOS", false},
		{"setup assistant rejected", "", "选择国家或地区", "中国大陆", false},
		{"terminal mount/timestamp rejected", "", "mounted /Volumes/REIMSPROV at 08:54", "Preparing to run macOS Installer...", false},
		{"terminal iso timestamp rejected", "", "2026-12-03 08:54:12 Dec startosinstall", "", false},
		{"terminal shell menu rejected", "终端 Shell 编辑 显示 窗口", "12 月 3 日 周 四 7 ： 12", "", false},
		{"long log text in body rejected", "", "Thursday, December 3 7:12", "Some very long non-wallpaper terminal output text here", false},
	} {
		if got := looksLikeMacOSLockClockHeader(tc.menu, tc.title, tc.body); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestDetectLoginScreenRejectsTerminalWithAccountNameAndRestart(t *testing.T) {
	r := &Runner{cfg: RunConfig{FullName: "test", AccountName: "test"}}
	menu := vision.ROIScan{Text: "终端 Shell 编辑 显示"}
	title := vision.ROIScan{Text: "-bash-3.2# sh /Volumes/REIMSHELP/install.sh\n2026-12-03 08:54:12 mount test"}
	body := vision.ROIScan{
		Text: "Preparing to run macOS Installer...\nInstalling provision.pkg for test\nRestarting...",
		Lines: []ocr.Line{
			{Text: "Preparing to run macOS Installer..."},
			{Text: "test"},
			{Text: "Restarting..."},
		},
	}
	if _, _, ok := r.detectLoginScreen(menu, title, body, vision.ROIScan{}, vision.ROIScan{}); ok {
		t.Fatal("Recovery Terminal printing 'test' and 'Restarting...' must NEVER match Login Screen")
	}
}

func TestFillAccountFormPrefersExactLabelOverSubtitle(t *testing.T) {
	lines := []ocr.Line{
		{Text: "Create a password to protect your Mac account", Rect: image.Rect(300, 180, 900, 210)},
		{Text: "Password:", Rect: image.Rect(320, 340, 440, 370)},
	}
	ln, ok := findFormFieldLabel(lines, []string{"Password", "密码"})
	if !ok || ln.Rect.Min.Y != 340 {
		t.Fatalf("expected exact Password label at Y=340, got ok=%v ln=%+v", ok, ln)
	}
}

func TestFillAccountFormRejectsMissingInputBoxAndMissingMaskDots(t *testing.T) {
	eng, err := rules.LoadEngine(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := RunConfig{
		VM: "builtin.driver.reims-macos:form-guard", Mode: ModeFull,
		GuestLang: "zh-Hans:0", FullName: "Reims User", AccountName: "reims",
		SecretSetting: "account_password", SLAAccepted: true,
	}
	bodyScan := vision.ROIScan{
		Text: "Password\nVerify",
		Lines: []ocr.Line{
			{Text: "Password", Rect: image.Rect(320, 360, 440, 390)},
			{Text: "Verify", Rect: image.Rect(320, 410, 440, 440)},
		},
	}

	// 1. Uniform blank light-mode screen (no input box next to Password) must pause without calling TypeSecret.
	mh1 := &mockHost{}
	r1, err := New(mh1, &mockLocator{host: mh1}, eng, t.TempDir(), cfg, Options{DisableSleep: true})
	if err != nil {
		t.Fatal(err)
	}
	blankLight := image.NewRGBA(image.Rect(0, 0, 1280, 720))
	for y := 0; y < 720; y++ {
		for x := 0; x < 1280; x++ {
			blankLight.SetRGBA(x, y, color.RGBA{236, 236, 236, 255})
		}
	}
	ctx1, cancel1 := context.WithCancel(context.Background())
	go func() {
		for i := 0; i < 100; i++ {
			if r1.Status().Status == StatusPausedForUser {
				cancel1()
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		cancel1()
	}()
	_ = r1.fillAccountForm(ctx1, blankLight, hostclient.ScreenshotMeta{}, bodyScan)
	if len(mh1.typedSecrets) != 0 {
		t.Fatalf("must NOT call TypeSecret when input box is missing, got %v", mh1.typedSecrets)
	}
	if st := r1.Status(); st.Status != StatusPausedForUser || st.PauseReason != "account_form_incomplete" {
		t.Fatalf("expected account_form_incomplete pause, got %+v", st)
	}

	// 2. Input boxes exist, but TypeSecret yields no bullet-dot delta -> pause immediately before Verify field!
	mh2 := &mockHost{
		suppressMaskDots: true,
		screens: []mockScreen{{
			drawInputFields: []image.Rectangle{
				image.Rect(460, 362, 700, 388),
				image.Rect(460, 412, 700, 438),
			},
		}},
	}
	r2, err := New(mh2, &mockLocator{host: mh2}, eng, t.TempDir(), cfg, Options{DisableSleep: true})
	if err != nil {
		t.Fatal(err)
	}
	formImg, _, _ := mh2.Screenshot(context.Background(), pluginsdk.ScreenshotRequest{})
	ctx2, cancel2 := context.WithCancel(context.Background())
	go func() {
		for i := 0; i < 100; i++ {
			if r2.Status().Status == StatusPausedForUser {
				cancel2()
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		cancel2()
	}()
	_ = r2.fillAccountForm(ctx2, formImg, hostclient.ScreenshotMeta{}, bodyScan)
	if len(mh2.typedSecrets) != 1 {
		t.Fatalf("expected abort after 1st failed mask-dots check without typing 2nd field, got %d TypeSecret calls", len(mh2.typedSecrets))
	}
	if st := r2.Status(); st.Status != StatusPausedForUser || st.PauseReason != "account_form_incomplete" {
		t.Fatalf("expected account_form_incomplete pause on missing mask dots, got %+v", st)
	}
}

func TestLoginUnlockRefusesClockHeaderOnlyAndMissingMaskDots(t *testing.T) {
	eng, err := rules.LoadEngine(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := RunConfig{
		VM: "builtin.driver.reims-macos:login-guard", Mode: ModeFull,
		GuestLang: "zh-Hans:0", FullName: "Reims User", AccountName: "reims",
		SecretSetting: "account_password", SLAAccepted: true, HasProvisionDisk: true,
	}

	// 1. Clock-header-only screen: sends one harmless shift wake, then pauses with ZERO TypeSecret calls.
	mh := &mockHost{
		screens: []mockScreen{{
			rois: map[string]vision.ROIScan{
				"title_band": scanText("Thursday, December 3\n7:12", image.Rect(400, 100, 880, 220)),
			},
		}},
	}
	r, err := New(mh, &mockLocator{host: mh}, eng, t.TempDir(), cfg, Options{DisableSleep: true})
	if err != nil {
		t.Fatal(err)
	}
	img, _, _ := mh.Screenshot(context.Background(), pluginsdk.ScreenshotRequest{})
	attempts := 0
	woke := false
	if err := r.tryUnlockLoginScreen(context.Background(), img, image.Point{}, false, "Thursday, December 3 7:12", &attempts, &woke); err != nil {
		t.Fatalf("first clock-header wake failed: %v", err)
	}
	if len(mh.typedSecrets) != 0 || !woke {
		t.Fatalf("clock-header-only wake must not type secret; secrets=%v woke=%v", mh.typedSecrets, woke)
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
	_ = r.tryUnlockLoginScreen(ctx, img, image.Point{}, false, "Thursday, December 3 7:12", &attempts, &woke)
	if len(mh.typedSecrets) != 0 {
		t.Fatalf("clock-header-only screen must NEVER call TypeSecret, got %v", mh.typedSecrets)
	}
	if st := r.Status(); st.Status != StatusPausedForUser || st.PauseReason != "login_screen_unconfirmed" {
		t.Fatalf("expected login_screen_unconfirmed pause, got %+v", st)
	}

	// 2. Confident login screen whose password field shows NO mask dots after TypeSecret must pause without pressing Return.
	mh2 := &mockHost{suppressMaskDots: true, screens: []mockScreen{{}}}
	r2, err := New(mh2, &mockLocator{host: mh2}, eng, t.TempDir(), cfg, Options{DisableSleep: true})
	if err != nil {
		t.Fatal(err)
	}
	img2, _, _ := mh2.Screenshot(context.Background(), pluginsdk.ScreenshotRequest{})
	ctx2, cancel2 := context.WithCancel(context.Background())
	go func() {
		for i := 0; i < 100; i++ {
			if r2.Status().Status == StatusPausedForUser {
				cancel2()
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		cancel2()
	}()
	attempts2 := 0
	woke2 := false
	_ = r2.tryUnlockLoginScreen(ctx2, img2, image.Pt(640, 427), true, "输入密码", &attempts2, &woke2)
	for _, k := range mh2.keys {
		if k == "ret" {
			t.Fatal("must NOT press Return when login password mask dots did not appear")
		}
	}
	if st := r2.Status(); st.Status != StatusPausedForUser || st.PauseReason != "login_unlock_failed" {
		t.Fatalf("expected login_unlock_failed pause, got %+v", st)
	}
}

func TestLoginUnlockPausesWhenAfterScreenshotFails(t *testing.T) {
	eng, err := rules.LoadEngine(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := RunConfig{
		VM: "builtin.driver.reims-macos:login-err", Mode: ModeFull,
		GuestLang: "zh-Hans:0", FullName: "Reims User", AccountName: "reims",
		SecretSetting: "account_password", SLAAccepted: true, HasProvisionDisk: true,
	}
	mh := &mockHost{
		screens:         []mockScreen{{}},
		screenshotErrAt: 2, // Call 1 = beforeImg (ok), Call 2 = afterImg (fails)
		screenshotErr:   errors.New("transient capture timeout"),
	}
	r, err := New(mh, &mockLocator{host: mh}, eng, t.TempDir(), cfg, Options{DisableSleep: true})
	if err != nil {
		t.Fatal(err)
	}
	baseImg := image.NewRGBA(image.Rect(0, 0, 1280, 720))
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
	attempts := 0
	woke := false
	_ = r.tryUnlockLoginScreen(ctx, baseImg, image.Pt(640, 427), true, "输入密码", &attempts, &woke)
	for _, k := range mh.keys {
		if k == "ret" {
			t.Fatal("must NOT press Return when post-TypeSecret screenshot fails")
		}
	}
	if attempts != 0 {
		t.Fatalf("expected loginAttempts not incremented on screenshot error, got %d", attempts)
	}
	if st := r.Status(); st.Status != StatusPausedForUser || st.PauseReason != "login_unlock_failed" {
		t.Fatalf("expected login_unlock_failed pause, got %+v", st)
	}
}

func TestWaitAfterRuleActionHonorsWaitChangeMSAndStopsOnVisualDiff(t *testing.T) {
	eng, err := rules.LoadEngine(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := RunConfig{
		VM: "builtin.driver.reims-macos:wait-change", Mode: ModeRecoveryOnly,
		GuestLang: "zh-Hans:0", SLAAccepted: true,
	}
	black := image.NewRGBA(image.Rect(0, 0, 160, 90))
	white := image.NewRGBA(image.Rect(0, 0, 160, 90))
	for i := 0; i < len(white.Pix); i += 4 {
		white.Pix[i], white.Pix[i+1], white.Pix[i+2], white.Pix[i+3] = 255, 255, 255, 255
	}
	mh := &mockHost{
		screenshotImgs: []image.Image{black, white},
	}
	r, err := New(mh, &mockLocator{host: mh}, eng, t.TempDir(), cfg, Options{
		PostActionWait: 10 * time.Millisecond,
		PollInterval:   10 * time.Millisecond,
		DisableSleep:   false,
	})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	rule := rules.Rule{
		ID:     "setup.create_account",
		Verify: rules.Verify{WaitChangeMS: 5000},
	}
	if err := r.waitAfterRuleAction(context.Background(), black, rule); err != nil {
		t.Fatalf("waitAfterRuleAction: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("waitAfterRuleAction did not exit early on visual change (elapsed=%v)", elapsed)
	}
	if mh.screenshotCalls < 2 {
		t.Fatalf("expected waitAfterRuleAction to poll until visual change, got %d captures", mh.screenshotCalls)
	}
}
