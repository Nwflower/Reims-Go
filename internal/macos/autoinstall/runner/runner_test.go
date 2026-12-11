package runner

import (
	"context"
	"errors"
	"image"
	"image/color"
	_ "image/jpeg"
	_ "image/png"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/macos/autoinstall/hostclient"
	"github.com/Nwflower/reims-go/internal/macos/autoinstall/ocr"
	"github.com/Nwflower/reims-go/internal/macos/autoinstall/rules"
	"github.com/Nwflower/reims-go/internal/macos/autoinstall/vision"
	"github.com/Nwflower/reims-go/pkg/pluginsdk"
)

type mockScreen struct {
	blank               bool
	vmStopped           bool
	appleProg           bool
	advanceOnlyAtBottom bool
	advanceOnScan       bool
	drawInputFields     []image.Rectangle
	rois                map[string]vision.ROIScan
	buttons             map[string][]vision.ButtonBox
}

type mockHost struct {
	mu               sync.Mutex
	screens          []mockScreen
	idx              int
	telemetry        pluginsdk.VMTelemetry
	sessionUpdates   []pluginsdk.SessionUpdateRequest
	sessionBegan     bool
	sessionEnded     bool
	beginErr         error
	beginPolicy      string
	ignoreHotkey     bool
	keyPressErr      error
	screenshotErrAt  int
	screenshotCalls  int
	screenshotErr    error
	screenshotImgs   []image.Image
	typedTexts       []string
	typedSecrets     []string
	keys             []string
	clicks           []image.Point
	finishInstall    int
	finishResp       map[string]any
	restarts         int
	takeoverOnce     bool
	lastPointer      image.Point
	secretDotPoints  []image.Point
	suppressMaskDots bool
}

func (m *mockHost) advance() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.idx < len(m.screens)-1 {
		m.idx++
	}
}

func (m *mockHost) current() mockScreen {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.screens) == 0 {
		return mockScreen{}
	}
	return m.screens[m.idx]
}

func (m *mockHost) BeginSession(_ context.Context, req pluginsdk.SessionBeginRequest) error {
	m.mu.Lock()
	m.sessionBegan = true
	m.beginPolicy = req.TakeoverPolicy
	err := m.beginErr
	m.mu.Unlock()
	return err
}

func (m *mockHost) UpdateSession(_ context.Context, req pluginsdk.SessionUpdateRequest) error {
	m.mu.Lock()
	m.sessionUpdates = append(m.sessionUpdates, req)
	m.mu.Unlock()
	return nil
}

func (m *mockHost) EndSession(_ context.Context, _ string) error {
	m.mu.Lock()
	m.sessionEnded = true
	m.mu.Unlock()
	return nil
}

func (m *mockHost) Confirm(_ context.Context, _ pluginsdk.ConfirmRequest) (pluginsdk.ConfirmResult, error) {
	return pluginsdk.ConfirmResult{Approved: true, UntilPhaseExit: true}, nil
}

func (m *mockHost) Notify(_ context.Context, _, _ string) error { return nil }

func (m *mockHost) Screenshot(_ context.Context, _ pluginsdk.ScreenshotRequest) (image.Image, hostclient.ScreenshotMeta, error) {
	m.mu.Lock()
	m.screenshotCalls++
	sErrAt := m.screenshotErrAt
	sCalls := m.screenshotCalls
	sErr := m.screenshotErr
	m.mu.Unlock()
	if sErr != nil && sErrAt > 0 && sCalls >= sErrAt {
		return nil, hostclient.ScreenshotMeta{}, sErr
	}
	m.mu.Lock()
	var customImg image.Image
	if len(m.screenshotImgs) > 0 {
		idx := sCalls - 1
		if idx >= len(m.screenshotImgs) {
			idx = len(m.screenshotImgs) - 1
		}
		customImg = m.screenshotImgs[idx]
	}
	m.mu.Unlock()
	if customImg != nil {
		return customImg, hostclient.ScreenshotMeta{Width: customImg.Bounds().Dx(), Height: customImg.Bounds().Dy()}, nil
	}
	sc := m.current()
	if sc.vmStopped {
		m.advance()
		return nil, hostclient.ScreenshotMeta{}, errors.New("vm_not_running: VM rebooting")
	}
	img := image.NewRGBA(image.Rect(0, 0, 1280, 720))
	if len(sc.drawInputFields) > 0 {
		// Light-mode macOS window background (#ECECEC) with white bordered input boxes.
		for y := 0; y < 720; y++ {
			for x := 0; x < 1280; x++ {
				img.SetRGBA(x, y, color.RGBA{236, 236, 236, 255})
			}
		}
		for _, r := range sc.drawInputFields {
			clamped := r.Intersect(img.Bounds())
			for y := clamped.Min.Y; y < clamped.Max.Y; y++ {
				for x := clamped.Min.X; x < clamped.Max.X; x++ {
					if y == clamped.Min.Y || y == clamped.Max.Y-1 || x == clamped.Min.X || x == clamped.Max.X-1 {
						img.SetRGBA(x, y, color.RGBA{180, 180, 180, 255})
					} else {
						img.SetRGBA(x, y, color.RGBA{255, 255, 255, 255})
					}
				}
			}
		}
	}
	m.mu.Lock()
	dots := append([]image.Point(nil), m.secretDotPoints...)
	m.mu.Unlock()
	for _, pt := range dots {
		// Paint 4 dark bullet dots centered around pt to simulate macOS NSSecureTextField bullets.
		for i := 0; i < 4; i++ {
			cx := pt.X - 24 + i*14
			for dy := -3; dy <= 3; dy++ {
				for dx := -3; dx <= 3; dx++ {
					px, py := cx+dx, pt.Y+dy
					if image.Pt(px, py).In(img.Bounds()) {
						img.SetRGBA(px, py, color.RGBA{20, 20, 20, 255})
					}
				}
			}
		}
	}
	if sc.appleProg {
		for y := 0; y < 720; y++ {
			for x := 0; x < 1280; x++ {
				img.SetRGBA(x, y, color.RGBA{4, 4, 4, 255})
			}
		}
		for y := 260; y < 350; y++ {
			for x := 600; x < 680; x++ {
				img.SetRGBA(x, y, color.RGBA{245, 245, 245, 255})
			}
		}
		for y := 460; y < 468; y++ {
			for x := 460; x < 820; x++ {
				img.SetRGBA(x, y, color.RGBA{180, 180, 180, 255})
			}
		}
		m.advance()
	}
	if sc.blank {
		m.advance()
	}
	return img, hostclient.ScreenshotMeta{Width: 1280, Height: 720, SourceWidth: 1280, SourceHeight: 720, Blank: sc.blank}, nil
}

func (m *mockHost) PointerMove(_ context.Context, _ string, x, y, _, _ int) error {
	m.mu.Lock()
	if m.takeoverOnce {
		m.takeoverOnce = false
		m.mu.Unlock()
		return errors.New("user_takeover: user touched mouse")
	}
	m.lastPointer = image.Pt(x, y)
	m.mu.Unlock()
	return nil
}

func (m *mockHost) PointerClick(_ context.Context, _, _ string) error {
	m.mu.Lock()
	pt := m.lastPointer
	m.clicks = append(m.clicks, pt)
	sc := m.screens[m.idx]
	m.mu.Unlock()
	if !sc.advanceOnlyAtBottom || pt.Y >= 580 {
		m.advance()
	}
	return nil
}

func (m *mockHost) KeyPress(_ context.Context, _, key string, mods ...string) error {
	m.mu.Lock()
	combo := key
	if len(mods) > 0 {
		combo = strings.Join(mods, "+") + "+" + key
	}
	m.keys = append(m.keys, combo)
	ignoreHotkey := m.ignoreHotkey
	kErr := m.keyPressErr
	m.mu.Unlock()
	if kErr != nil {
		return kErr
	}
	if combo != "meta_l+a" && !(ignoreHotkey && combo == "shift+meta_l+t") {
		m.advance()
	}
	return nil
}

func (m *mockHost) TypeText(_ context.Context, _, text string) (int, error) {
	m.mu.Lock()
	m.typedTexts = append(m.typedTexts, text)
	m.mu.Unlock()
	if strings.Contains(text, "install.sh") {
		m.advance()
	}
	return len(text), nil
}

func (m *mockHost) TypeSecret(_ context.Context, _, setting string) (int, error) {
	m.mu.Lock()
	m.typedSecrets = append(m.typedSecrets, setting)
	if !m.suppressMaskDots {
		pt := m.lastPointer
		if pt == (image.Point{}) {
			pt = image.Pt(640, 620)
		}
		m.secretDotPoints = append(m.secretDotPoints, pt)
	}
	m.mu.Unlock()
	return 12, nil
}

func (m *mockHost) FinishInstall(_ context.Context, _ string) (map[string]any, error) {
	m.mu.Lock()
	m.finishInstall++
	resp := m.finishResp
	m.mu.Unlock()
	if resp != nil {
		return resp, nil
	}
	return map[string]any{"ok": true}, nil
}

func (m *mockHost) RestartVM(_ context.Context, _ string) (map[string]any, error) {
	m.mu.Lock()
	m.restarts++
	m.mu.Unlock()
	m.advance()
	return map[string]any{"ok": true}, nil
}

func (m *mockHost) Telemetry(_ context.Context, _ string) (pluginsdk.VMTelemetry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.telemetry, nil
}

func (m *mockHost) DownloadAndWait(_ context.Context, _ ocr.DownloadOptions) (string, error) {
	return "", errors.New("unused")
}

type mockLocator struct {
	host *mockHost
}

func (l *mockLocator) ScanROI(_ context.Context, _ image.Image, roiName string, _ *image.Point) (vision.ROIScan, error) {
	sc := l.host.current()
	if s, ok := sc.rois[roiName]; ok {
		if sc.advanceOnScan && roiName == "terminal" {
			l.host.advance()
		}
		return s, nil
	}
	return vision.ROIScan{}, nil
}

func (l *mockLocator) ScanButtons(_ context.Context, _ image.Image, roiName string) ([]vision.ButtonBox, error) {
	sc := l.host.current()
	if btns, ok := sc.buttons[roiName]; ok {
		return btns, nil
	}
	return nil, nil
}

func scanText(text string, rect image.Rectangle) vision.ROIScan {
	return vision.ROIScan{
		ROI:   rect,
		Text:  text,
		Lines: []ocr.Line{{Text: text, Rect: rect, Words: []ocr.Word{{Text: text, Rect: rect}}}},
	}
}

func TestStage0To6OfflineEndToEndFlow(t *testing.T) {
	dataDir := t.TempDir()
	eng, err := rules.LoadEngine(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	continueBtn := []vision.ButtonBox{{Rect: image.Rect(920, 620, 1080, 660), Center: image.Pt(1000, 640), Enabled: true, Text: "Continue"}}
	agreeBtn := []vision.ButtonBox{{Rect: image.Rect(920, 620, 1080, 660), Center: image.Pt(1000, 640), Enabled: true, Text: "Agree"}}

	mh := &mockHost{
		telemetry: pluginsdk.VMTelemetry{State: "running", Phase: "installer", DiskBytes: 4 << 30, DiskDeltaBytes: 10 << 20, CPUPercent: 45},
		screens: []mockScreen{
			// 0: Boot blank
			{blank: true},
			// 1: Recovery language selector
			{rois: map[string]vision.ROIScan{"body": scanText("以简体中文作为主要语言", image.Rect(300, 200, 900, 260))}},
			// 2: Recovery main (opens Terminal via Shift+Cmd+T hotkey)
			{rois: map[string]vision.ROIScan{
				"menu_bar": scanText("实用工具", image.Rect(200, 4, 280, 28)),
				"body":     scanText("重新安装 macOS", image.Rect(400, 250, 800, 310)),
			}},
			// 3: Terminal open -> runner types install.sh
			{rois: map[string]vision.ROIScan{
				"menu_bar": scanText("终端 Shell 编辑", image.Rect(40, 4, 260, 28)),
				"terminal": scanText("-bash-3.2#", image.Rect(100, 100, 400, 140)),
			}},
			// 4: Terminal output shows startosinstall -> transitions to Stage 3
			{advanceOnScan: true, rois: map[string]vision.ROIScan{"terminal": scanText("Formatting Macintosh HD... Extracting... startosinstall", image.Rect(100, 100, 900, 240))}},
			// 5: Stage 3 Win10 cold reboot transient stopped state
			{vmStopped: true},
			// 6: Stage 3 Apple progress bar
			{appleProg: true},
			// 7: Stage 3 first Setup Assistant detection -> triggers Stage 4 finish_install + restart!
			{rois: map[string]vision.ROIScan{"title_band": scanText("选择国家或地区", image.Rect(300, 120, 900, 180))}},
			// 8: Post-restart Setup Assistant: Region
			{
				rois:    map[string]vision.ROIScan{"title_band": scanText("Select Your Country or Region", image.Rect(300, 120, 900, 180))},
				buttons: map[string][]vision.ButtonBox{"action_bar": continueBtn},
			},
			// 9: Create Computer Account (clicks Continue after FullName, AccountName, TypeSecret x2)
			{
				advanceOnlyAtBottom: true,
				drawInputFields: []image.Rectangle{
					image.Rect(460, 262, 700, 288),
					image.Rect(460, 312, 700, 338),
					image.Rect(460, 362, 700, 388),
					image.Rect(460, 412, 700, 438),
				},
				rois: map[string]vision.ROIScan{
					"title_band": scanText("Create a Computer Account", image.Rect(300, 120, 900, 180)),
					"body": {
						Text: "Full Name\nAccount Name\nPassword\nVerify",
						Lines: []ocr.Line{
							{Text: "Full Name", Rect: image.Rect(320, 260, 440, 290)},
							{Text: "Account Name", Rect: image.Rect(320, 310, 440, 340)},
							{Text: "Password", Rect: image.Rect(320, 360, 440, 390)},
							{Text: "Verify", Rect: image.Rect(320, 410, 440, 440)},
						},
					},
				},
				buttons: map[string][]vision.ButtonBox{"action_bar": continueBtn},
			},
			// 10: Online Apple Account -> Set Up Later
			{
				rois: map[string]vision.ROIScan{
					"title_band": scanText("Sign In with Your Apple Account", image.Rect(300, 120, 900, 180)),
					"action_bar": scanText("Set Up Later", image.Rect(320, 620, 480, 650)),
				},
			},
			// 11: Skip Apple Account confirmation modal -> Skip
			{
				rois: map[string]vision.ROIScan{
					"modal": {
						Text: "Are you sure you want to skip?\nSkip",
						Lines: []ocr.Line{
							{Text: "Are you sure you want to skip?", Rect: image.Rect(420, 260, 860, 300)},
							{Text: "Skip", Rect: image.Rect(740, 420, 820, 455)},
						},
					},
				},
			},
			// 12: Terms and Conditions (requires SLA accepted!)
			{
				rois:    map[string]vision.ROIScan{"title_band": scanText("Terms and Conditions", image.Rect(300, 120, 900, 180))},
				buttons: map[string][]vision.ButtonBox{"action_bar": agreeBtn},
			},
			// 13: FileVault (explicitly skipped!)
			{
				rois: map[string]vision.ROIScan{
					"title_band": scanText("Your Mac is Ready for FileVault", image.Rect(300, 120, 900, 180)),
					"action_bar": scanText("Not Now", image.Rect(320, 620, 460, 650)),
				},
			},
			// 14: Keyboard Setup Assistant on first desktop -> Cmd+Q
			{
				rois: map[string]vision.ROIScan{
					"modal": scanText("Keyboard Setup Assistant", image.Rect(400, 220, 860, 280)),
				},
			},
			// 15: Usable Desktop (2 consecutive stable frames)
			{
				rois: map[string]vision.ROIScan{
					"menu_bar": scanText("Finder File Edit View Go Window Help 14:25", image.Rect(10, 4, 1260, 28)),
				},
			},
		},
	}

	r, err := New(mh, &mockLocator{host: mh}, eng, dataDir, RunConfig{
		VM:          "builtin.guest.macos:sequoia-auto",
		GuestLang:   "zh-Hans:0",
		FullName:    "Reims User",
		AccountName: "reimsuser",
		SLAAccepted: true,
		Appearance:  "auto",
	}, Options{DisableSleep: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r.Start(ctx)
	r.Wait()

	st := r.Status()
	if st.Status != StatusCompleted || st.Stage != StageDesktopReady {
		t.Fatalf("expected completed desktop stage, got status=%s stage=%s idx=%d rules=%v msg=%q pause=%q", st.Status, st.Stage, mh.idx, st.MatchedRules, st.Message, st.PauseReason)
	}
	if !mh.sessionBegan || !mh.sessionEnded {
		t.Fatalf("expected session begin/end, got began=%v ended=%v", mh.sessionBegan, mh.sessionEnded)
	}
	if mh.finishInstall != 1 || mh.restarts != 1 {
		t.Fatalf("expected exactly 1 finish_install and 1 restart, got finish=%d restart=%d", mh.finishInstall, mh.restarts)
	}
	if len(mh.typedSecrets) != 2 {
		t.Fatalf("expected Password + Verify typed via typeSecret (2 calls), got %v", mh.typedSecrets)
	}
	// Verify checkpoint contains zero plaintext passwords.
	cpBytes, err := os.ReadFile(checkpointPath(dataDir, "builtin.guest.macos:sequoia-auto"))
	if err != nil {
		t.Fatalf("missing checkpoint: %v", err)
	}
	if strings.Contains(strings.ToLower(string(cpBytes)), "password_plain") {
		t.Fatal("checkpoint must never store plaintext password")
	}
	// Verify Keyboard Setup Assistant closed with Cmd+Q.
	foundCmdQ := false
	for _, k := range mh.keys {
		if k == "meta_l+q" {
			foundCmdQ = true
		}
	}
	if !foundCmdQ {
		t.Fatalf("expected meta_l+q for Keyboard Setup Assistant, got keys=%v", mh.keys)
	}
}

func TestNonEmptyDiskRefusalPausesForUser(t *testing.T) {
	dataDir := t.TempDir()
	eng, err := rules.LoadEngine(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	mh := &mockHost{
		screens: []mockScreen{
			{rois: map[string]vision.ROIScan{
				"menu_bar": scanText("Utilities", image.Rect(200, 4, 280, 28)),
				"body":     scanText("Reinstall macOS", image.Rect(400, 250, 800, 310)),
			}},
			{rois: map[string]vision.ROIScan{
				"menu_bar": scanText("Terminal Shell Edit", image.Rect(40, 4, 260, 28)),
				"terminal": scanText("-bash-3.2#", image.Rect(100, 100, 400, 140)),
			}},
			{rois: map[string]vision.ROIScan{"terminal": scanText("Refusing to erase non-empty disk /dev/disk0", image.Rect(100, 100, 900, 240))}},
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r, err := New(mh, &mockLocator{host: mh}, eng, dataDir, RunConfig{
		VM: "builtin.guest.macos:nonempty", GuestLang: "en-US:0", FullName: "Test", AccountName: "test", SLAAccepted: true,
	}, Options{DisableSleep: true})
	if err != nil {
		t.Fatal(err)
	}
	r.Start(ctx)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if r.Status().Status == StatusPausedForUser {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	st := r.Status()
	if st.Status != StatusPausedForUser || !strings.Contains(st.PauseReason, "terminal_safety_stop") {
		t.Fatalf("expected terminal safety pause on non-empty disk, got %+v", st)
	}
	r.Stop()
	r.Wait()
}

func TestUnknownPagePauseRedactsUserAndResumes(t *testing.T) {
	dataDir := t.TempDir()
	eng, err := rules.LoadEngine(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	// Pre-seed checkpoint at Stage 5 so test jumps straight to Setup Assistant.
	_ = saveCheckpoint(dataDir, Checkpoint{
		VM:                "builtin.guest.macos:unknown",
		Stage:             StageSetupAssistant,
		Status:            StatusPausedForUser,
		FinishInstallDone: true,
		Config:            RunConfig{VM: "builtin.guest.macos:unknown", GuestLang: "en-US:0", FullName: "Alice SecretName", AccountName: "alice", SLAAccepted: true},
	})
	mh := &mockHost{
		screens: []mockScreen{
			{rois: map[string]vision.ROIScan{"title_band": scanText("Brand New macOS 27 Feature for Alice SecretName", image.Rect(200, 120, 900, 180))}},
			{rois: map[string]vision.ROIScan{"menu_bar": scanText("Finder File Edit View Go 10:00", image.Rect(10, 4, 1260, 28))}},
		},
	}

	r, err := New(mh, &mockLocator{host: mh}, eng, dataDir, RunConfig{
		VM: "builtin.guest.macos:unknown", GuestLang: "en-US:0", FullName: "Alice SecretName", AccountName: "alice", SLAAccepted: true,
	}, Options{DisableSleep: true})
	if err != nil {
		t.Fatal(err)
	}
	r.Start(context.Background())

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if r.Status().Status == StatusPausedForUser {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	st := r.Status()
	if st.Status != StatusPausedForUser || st.PauseReason != "unknown_setup_page" {
		t.Fatalf("expected unknown_setup_page pause, got %+v", st)
	}
	if strings.Contains(st.UnknownPageSummary, "Alice SecretName") {
		t.Fatalf("unknown page summary leaked user full name: %q", st.UnknownPageSummary)
	}

	// User manually clicks past the unknown page -> Resume completes to Desktop!
	mh.advance()
	r.Resume()
	r.Wait()
	if r.Status().Status != StatusCompleted {
		t.Fatalf("expected resume to reach completed desktop, got %+v", r.Status())
	}
}
