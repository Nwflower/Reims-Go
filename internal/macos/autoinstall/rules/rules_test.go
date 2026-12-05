package rules

import (
	"image"
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/macos/autoinstall/ocr"
)

func TestNormalizeAndFuzzyMatch(t *testing.T) {
	if got := NormalizeText("  实 用 工 具… "); got != "实用工具" {
		t.Fatalf("NormalizeText = %q, want 实用工具", got)
	}
	if !MatchPhrase("悄 后 设 置", "稍后设置", true) {
		t.Fatal("fuzzy match should tolerate single CJK OCR error (悄后设置 ~ 稍后设置)")
	}
	if !MatchPhrase("ContInue", "Continue", true) {
		t.Fatal("case-insensitive match should match ContInue")
	}
	// Negation guard must never allow "不使用" to match positive "使用",
	// including fuzzy substitution/insertion windows at start=0.
	if MatchPhrase("确定不使用定位服务", "使用定位服务", true) {
		t.Fatal("negation collision guard failed")
	}
	if MatchPhrase("不同意します", "同意します", true) {
		t.Fatal("negated Japanese phrase must not fuzzy-match positive needle")
	}
	if MatchPhrase("不使用定位", "请使用定位", true) {
		t.Fatal("negated-prefix substitution window must not fuzzy-match positive needle")
	}
}

func TestLoadEngineAndOverlayAndHighRisk(t *testing.T) {
	dataDir := t.TempDir()
	rulesDir := filepath.Join(dataDir, "rules")
	if err := os.MkdirAll(rulesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	patch := `{
	  "version": 1,
	  "rules": [
	    {
	      "id": "setup.custom_macos27",
	      "stage": "setup_assistant",
	      "priority": 95,
	      "match": { "roi": "title_band", "any_of": ["Future macOS 27 Page"] },
	      "actions": [{ "op": "key", "key": "ret" }]
	    }
	  ]
	}`
	if err := os.WriteFile(filepath.Join(rulesDir, "patch.json"), []byte(patch), 0o644); err != nil {
		t.Fatal(err)
	}

	eng, err := LoadEngine(dataDir)
	if err != nil {
		t.Fatalf("LoadEngine: %v", err)
	}
	// Built-in online Setup Assistant rule matches.
	r, ok := eng.MatchScreen("setup_assistant", map[string]string{
		"title_band": "Sign In with Your Apple Account",
	})
	if !ok || r.ID != "setup.apple_account" {
		t.Fatalf("expected setup.apple_account, got %+v %v", r.ID, ok)
	}
	// Modal rule has higher priority than underlying title_band rule.
	rModal, ok := eng.MatchScreen("setup_assistant", map[string]string{
		"title_band": "Sign In with Your Apple Account",
		"modal":      "Are you sure you want to skip signing in?",
	})
	if !ok || rModal.ID != "setup.apple_account_skip_modal" {
		t.Fatalf("expected skip modal priority override, got %+v %v", rModal.ID, ok)
	}
	// User overlay JSON rule matches.
	rPatch, ok := eng.MatchScreen("setup_assistant", map[string]string{
		"title_band": "Future macOS 27 Page",
	})
	if !ok || rPatch.ID != "setup.custom_macos27" {
		t.Fatalf("expected overlay patch rule, got %+v %v", rPatch.ID, ok)
	}
	// High-risk keyword detection catches non-empty disk refusal, recovery key screens,
	// and single-char OCR typos without false-positiving on benign words like "Please" or "Ease".
	for _, sample := range []string{
		"Refusing to erase non-empty disk /dev/disk0",
		"Save your Recovery Key before continuing",
		"Multiple eligible disks found [y/N]",
		"Are you sure you want to erasc Macintosh HD?",
		"Save your recovery kev now",
		"Installatlon failed unexpectedly",
	} {
		if _, hit := DetectHighRiskKeyword(sample); !hit {
			t.Fatalf("expected high-risk detection for %q", sample)
		}
	}
	for _, safe := range []string{
		"Please select your country or region",
		"Ease of access settings",
		"Do not erasc existing files",
	} {
		if kw, hit := DetectHighRiskKeyword(safe); hit {
			t.Fatalf("benign text %q falsely triggered high-risk keyword %q", safe, kw)
		}
	}
}

func TestFindHitLocatesExactCJKMenuItem(t *testing.T) {
	// Simulates Windows.Media.Ocr emitting per-character CJK words on one Recovery menu bar line.
	lines := []ocr.Line{{
		Text: "恢 复 文 件 编 辑 实 用 工 具 窗 口",
		Rect: image.Rect(40, 4, 340, 22),
		Words: []ocr.Word{
			{Text: "恢", Rect: image.Rect(40, 4, 58, 22)},
			{Text: "复", Rect: image.Rect(58, 4, 76, 22)},
			{Text: "文", Rect: image.Rect(92, 4, 110, 22)},
			{Text: "件", Rect: image.Rect(110, 4, 128, 22)},
			{Text: "编", Rect: image.Rect(144, 4, 162, 22)},
			{Text: "辑", Rect: image.Rect(162, 4, 180, 22)},
			{Text: "实", Rect: image.Rect(196, 4, 214, 22)},
			{Text: "用", Rect: image.Rect(214, 4, 232, 22)},
			{Text: "工", Rect: image.Rect(232, 4, 250, 22)},
			{Text: "具", Rect: image.Rect(250, 4, 268, 22)},
			{Text: "窗", Rect: image.Rect(284, 4, 302, 22)},
			{Text: "口", Rect: image.Rect(302, 4, 320, 22)},
		},
	}}
	_, pt, ok := FindHit(lines, []string{"Utilities", "实用工具"}, true)
	if !ok {
		t.Fatal("expected to locate 实用工具")
	}
	if pt.X < 196 || pt.X > 268 {
		t.Fatalf("clicked X=%d outside 实用工具 bounds [196,268] (regression: hit 文/件/编辑)", pt.X)
	}
}

func TestTerminalHighRiskAllowsBlankDiskErase(t *testing.T) {
	normal := `No writable volume found; detected blank VM disk: /dev/disk0 (68.7 GB, QEMU NVMe Ctrl)
Formatting /dev/disk0 as APFS (Macintosh HD, GPT)...
Started erase on disk0
Finished erase on disk0
Using target volume: /Volumes/Macintosh HD
Copying InstallAssistant.pkg as SharedSupport.dmg`
	if kw, bad := DetectTerminalHighRiskKeyword(normal); bad {
		t.Fatalf("normal blank-disk install.sh output must not trigger terminal high-risk stop, matched %q", kw)
	}
	for _, danger := range []string{
		"Found 1 disk >= 30 GB that already has partitions: /dev/disk0",
		"Erase /dev/disk0 as APFS? All data on it will be lost! [y/N]:",
		"Refusing to erase a non-blank disk non-interactively.",
		"No writable target volume found under /Volumes.",
	} {
		if _, bad := DetectTerminalHighRiskKeyword(danger); !bad {
			t.Fatalf("expected terminal high-risk stop for %q", danger)
		}
	}
}

func TestMatchScreenFallsBackToFullWhenROIHoldsOnlyNoise(t *testing.T) {
	eng, err := LoadEngine(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Single-symbol back button "<" in title_band must not block falling back to full text.
	r, ok := eng.MatchScreen("setup_assistant", map[string]string{
		"title_band": "<",
		"body":       "选择国家或地区\n阿尔巴尼亚",
		"full":       "<\n选择国家或地区\n阿尔巴尼亚",
	})
	if !ok || r.ID != "setup.region" {
		t.Fatalf("expected setup.region via full fallback when title_band is noise, got ok=%v id=%q", ok, r.ID)
	}
	// Meaningful heading text in title_band stays scoped to title_band.
	r2, ok := eng.MatchScreen("setup_assistant", map[string]string{
		"title_band": "Data & Privacy",
		"body":       "Accessibility information",
		"full":       "Data & Privacy\nAccessibility information",
	})
	if !ok || r2.ID != "setup.privacy" {
		t.Fatalf("expected setup.privacy from title_band, got ok=%v id=%q", ok, r2.ID)
	}
}

func TestDisagreeAndNegatedButtonsNeverFalseMatchAgree(t *testing.T) {
	if MatchPhrase("Disagree", "Agree", true) {
		t.Fatal("Disagree must never match Agree")
	}
	if MatchPhrase("不同意", "同意", true) {
		t.Fatal("不同意 must never match 同意")
	}
	// Action bar containing both "Disagree" and "Agree" must click "Agree".
	enLines := []ocr.Line{{
		Text: "Disagree Agree",
		Rect: image.Rect(700, 620, 1080, 660),
		Words: []ocr.Word{
			{Text: "Disagree", Rect: image.Rect(700, 620, 860, 660)},
			{Text: "Agree", Rect: image.Rect(920, 620, 1080, 660)},
		},
	}}
	_, enPt, ok := FindHit(enLines, []string{"Agree", "同意"}, true)
	if !ok || enPt.X < 920 || enPt.X > 1080 {
		t.Fatalf("expected click on Agree [920,1080], got ok=%v pt=%v", ok, enPt)
	}

	// Chinese action bar containing "上一步 不同意 同意" with single-char CJK WinOCR words must click "同意".
	zhLines := []ocr.Line{{
		Text: "上 一 步 不 同 意 同 意",
		Rect: image.Rect(600, 620, 1080, 660),
		Words: []ocr.Word{
			{Text: "上", Rect: image.Rect(600, 620, 620, 660)},
			{Text: "一", Rect: image.Rect(620, 620, 640, 660)},
			{Text: "步", Rect: image.Rect(640, 620, 660, 660)},
			{Text: "不", Rect: image.Rect(760, 620, 780, 660)},
			{Text: "同", Rect: image.Rect(780, 620, 800, 660)},
			{Text: "意", Rect: image.Rect(800, 620, 820, 660)},
			{Text: "同", Rect: image.Rect(960, 620, 980, 660)},
			{Text: "意", Rect: image.Rect(980, 620, 1000, 660)},
		},
	}}
	_, zhPt, ok := FindHit(zhLines, []string{"Agree", "同意"}, true)
	if !ok || zhPt.X < 960 || zhPt.X > 1000 {
		t.Fatalf("expected click on 同意 [960,1000], got ok=%v pt=%v", ok, zhPt)
	}

	// Setup Hello priority must not hijack specific title_band pages whose body contains "hello"/"你好".
	eng, err := LoadEngine(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rule, ok := eng.MatchScreen("setup_assistant", map[string]string{
		"title_band": "Create a Computer Account",
		"body":       "Full Name: Hello User",
		"full":       "Create a Computer Account\nFull Name: Hello User",
	})
	if !ok || rule.ID != "setup.create_account" {
		t.Fatalf("expected setup.create_account over setup.hello, got ok=%v id=%q", ok, rule.ID)
	}
}

func TestFindHitPrefersStandaloneButtonOverBodyProse(t *testing.T) {
	// 1. Apple Account skip confirmation modal: prose sentence contains "skip"
	//    above the standalone "Skip" button. FindHit MUST click the button at Y=420.
	modalLines := []ocr.Line{
		{
			Text: "Are you sure you want to skip setting up an Apple Account?",
			Rect: image.Rect(300, 260, 960, 290),
			Words: []ocr.Word{
				{Text: "Are", Rect: image.Rect(300, 260, 340, 290)},
				{Text: "you", Rect: image.Rect(345, 260, 385, 290)},
				{Text: "sure", Rect: image.Rect(390, 260, 440, 290)},
				{Text: "you", Rect: image.Rect(445, 260, 485, 290)},
				{Text: "want", Rect: image.Rect(490, 260, 540, 290)},
				{Text: "to", Rect: image.Rect(545, 260, 570, 290)},
				{Text: "skip", Rect: image.Rect(575, 260, 625, 290)},
				{Text: "setting", Rect: image.Rect(630, 260, 700, 290)},
				{Text: "up", Rect: image.Rect(705, 260, 735, 290)},
			},
		},
		{
			Text:  "Skip",
			Rect:  image.Rect(740, 410, 820, 445),
			Words: []ocr.Word{{Text: "Skip", Rect: image.Rect(740, 410, 820, 445)}},
		},
	}
	_, pt, ok := FindHit(modalLines, []string{"Skip", "跳过", "略過"}, true)
	if !ok || pt.Y < 410 || pt.Y > 445 {
		t.Fatalf("expected click on Skip button at Y=[410,445], got ok=%v pt=%v", ok, pt)
	}

	// 2. Two-button row ("Cancel   Skip") at Y=410 still beats long prose at Y=260.
	modalTwoBtn := []ocr.Line{
		modalLines[0],
		{
			Text: "Cancel Skip",
			Rect: image.Rect(600, 410, 820, 445),
			Words: []ocr.Word{
				{Text: "Cancel", Rect: image.Rect(600, 410, 690, 445)},
				{Text: "Skip", Rect: image.Rect(740, 410, 820, 445)},
			},
		},
	}
	_, pt2, ok := FindHit(modalTwoBtn, []string{"Skip", "跳过"}, true)
	if !ok || pt2.Y < 410 || pt2.X < 740 {
		t.Fatalf("expected click on Skip button [740..820, 410..445], got ok=%v pt=%v", ok, pt2)
	}

	// 3. Multi-word modal button "Don't Use" beats body sentence containing "don't want to use".
	locModal := []ocr.Line{
		{
			Text: "Are you sure you don't use Location Services?",
			Rect: image.Rect(300, 260, 920, 290),
			Words: []ocr.Word{
				{Text: "Are", Rect: image.Rect(300, 260, 340, 290)},
				{Text: "you", Rect: image.Rect(345, 260, 385, 290)},
				{Text: "sure", Rect: image.Rect(390, 260, 440, 290)},
				{Text: "you", Rect: image.Rect(445, 260, 485, 290)},
				{Text: "don't", Rect: image.Rect(490, 260, 550, 290)},
				{Text: "use", Rect: image.Rect(555, 260, 595, 290)},
				{Text: "Location", Rect: image.Rect(600, 260, 690, 290)},
			},
		},
		{
			Text: "Don't Use",
			Rect: image.Rect(710, 415, 830, 448),
			Words: []ocr.Word{
				{Text: "Don't", Rect: image.Rect(710, 415, 770, 448)},
				{Text: "Use", Rect: image.Rect(775, 415, 830, 448)},
			},
		},
	}
	_, pt3, ok := FindHit(locModal, []string{"Don't Use", "不使用"}, true)
	if !ok || pt3.Y < 415 {
		t.Fatalf("expected click on Don't Use button at Y=[415,448], got ok=%v pt=%v", ok, pt3)
	}
}

func TestShortASCIIFuzzyGuardAndRecoveryMainSpecificity(t *testing.T) {
	// 4-5 char pure-ASCII needles must not fuzzy-match unrelated 3-5 char substrings.
	for _, sample := range []string{"desire", "Sir", "Air", "Skipper's ship", "Site Settings"} {
		if MatchPhrase(sample, "Siri", true) {
			t.Fatalf("short ASCII fuzzy match falsely matched %q against Siri", sample)
		}
	}
	if !MatchPhrase("Ask Siri", "Siri", true) {
		t.Fatal("exact normalized match for Siri must still work")
	}

	eng, err := LoadEngine(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Bare "Disk Utility" text (e.g. in Terminal help output) must not match recovery.main.
	if r, ok := eng.MatchScreen("recovery", map[string]string{
		"body": "Open Disk Utility to erase your disk",
		"full": "Open Disk Utility to erase your disk",
	}); ok && r.ID == "recovery.main" {
		t.Fatalf("bare Disk Utility text must not trigger recovery.main: %+v", r)
	}
	// Explicit Reinstall macOS still matches recovery.main.
	if r, ok := eng.MatchScreen("recovery", map[string]string{
		"body": "Reinstall macOS Sequoia",
		"full": "Reinstall macOS Sequoia",
	}); !ok || r.ID != "recovery.main" {
		t.Fatalf("expected recovery.main for Reinstall macOS, got ok=%v id=%q", ok, r.ID)
	}
}
