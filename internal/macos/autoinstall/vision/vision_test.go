package vision

import (
	"context"
	"image"
	"image/color"
	"testing"

	"github.com/Nwflower/reims-go/internal/macos/autoinstall/ocr"
)

func TestDetectAccentButtonsAndCheckboxAndAppleProgress(t *testing.T) {
	// 1. Blue #007AFF button + checked/unchecked checkbox.
	img := image.NewRGBA(image.Rect(0, 0, 1280, 720))
	fillRect(img, img.Bounds(), color.RGBA{242, 242, 247, 255})
	blue := color.RGBA{0, 122, 255, 255}
	btnRect := image.Rect(920, 610, 1080, 650)
	fillRect(img, btnRect, blue)
	// Checked box left of label at (360, 420)
	fillRect(img, image.Rect(334, 412, 352, 430), blue)
	// Unchecked box left of label at (360, 470)
	fillRect(img, image.Rect(334, 462, 352, 480), color.RGBA{210, 210, 214, 255})

	buttons := DetectAccentButtons(img, ResolveROI("action_bar", 1280, 720, nil))
	if len(buttons) != 1 {
		t.Fatalf("expected 1 accent button, got %+v", buttons)
	}
	if !buttons[0].Center.In(btnRect) {
		t.Fatalf("button center %v outside %v", buttons[0].Center, btnRect)
	}
	checked, _, _ := ProbeCheckboxState(img, image.Rect(360, 410, 560, 434))
	if !checked {
		t.Fatal("expected checked checkbox to return true")
	}
	unchecked, _, _ := ProbeCheckboxState(img, image.Rect(360, 460, 560, 484))
	if unchecked {
		t.Fatal("expected unchecked checkbox to return false")
	}

	// 2. Apple logo + horizontal progress bar screen (>85% black).
	boot := image.NewRGBA(image.Rect(0, 0, 1280, 720))
	fillRect(boot, boot.Bounds(), color.RGBA{4, 4, 4, 255})
	fillRect(boot, image.Rect(600, 260, 680, 350), color.RGBA{245, 245, 245, 255}) // logo
	fillRect(boot, image.Rect(460, 460, 820, 468), color.RGBA{180, 180, 180, 255}) // progress bar
	if !DetectAppleProgress(boot) {
		t.Fatal("expected Apple progress screen to be detected")
	}
	if DetectAppleProgress(img) {
		t.Fatal("light setup screen must not be detected as Apple progress screen")
	}

	// 3. Password mask dots pixel delta (without OCR).
	before := image.NewRGBA(image.Rect(0, 0, 400, 100))
	after := image.NewRGBA(image.Rect(0, 0, 400, 100))
	fillRect(before, before.Bounds(), color.RGBA{255, 255, 255, 255})
	fillRect(after, after.Bounds(), color.RGBA{255, 255, 255, 255})
	field := image.Rect(100, 30, 300, 60)
	if DetectMaskDotsDelta(before, after, field) {
		t.Fatal("identical frames should not report password mask dots")
	}
	for i := 0; i < 6; i++ {
		fillRect(after, image.Rect(112+i*12, 42, 118+i*12, 48), color.RGBA{20, 20, 20, 255})
	}
	if !DetectMaskDotsDelta(before, after, field) {
		t.Fatal("expected password mask dots delta to return true")
	}

	// 4. Desktop readiness multi-signal check.
	menuLines := []ocr.Line{
		{Text: "访 达  文 件  编 辑  显 示  前 往  窗 口  帮 助   12:30"},
	}
	if !DetectDesktopReady(menuLines, "") {
		t.Fatal("expected Chinese Finder desktop menu bar + clock to report desktop ready")
	}
	if DetectDesktopReady(menuLines, "Keyboard Setup Assistant") {
		t.Fatal("desktop with open Keyboard Setup Assistant must not report ready")
	}
	zhWinOCRLines := []ocr.Line{{Text: "访 达 文 件 编 辑 显 示 前 往 窗 口 帮 助 上午7 ： 12"}}
	if !DetectDesktopReady(zhWinOCRLines, "") {
		t.Fatal("Chinese WinRT OCR menu bar with fullwidth spaced colon must report desktop ready")
	}
}

func TestUpscale2xRespectsMaxDimension(t *testing.T) {
	small := image.NewRGBA(image.Rect(0, 0, 1920, 40))
	up, scale := Upscale2x(small, 2600)
	if up.Bounds().Dx() > 2600 || scale >= 2.0 {
		t.Fatalf("Upscale2x exceeded Win10 MaxImageDimension=2600: %v scale=%f", up.Bounds(), scale)
	}
}

func TestTitleBandCoversSetupAssistantHeading(t *testing.T) {
	tb := ResolveROI("title_band", 1920, 1080, nil)
	// macOS Sequoia/Tahoe Setup Assistant titles ("选择国家或地区") sit at Y=38%..44% (410..475px on 1080p).
	heading := image.Pt(780, 425)
	if !heading.In(tb) {
		t.Fatalf("title_band %v must contain Setup Assistant heading at %v", tb, heading)
	}
}

type maxDimCheckingEngine struct {
	maxDim    int
	seenSizes []image.Point
}

func (e *maxDimCheckingEngine) Name() string      { return "check" }
func (e *maxDimCheckingEngine) MaxDimension() int { return e.maxDim }
func (e *maxDimCheckingEngine) Close() error      { return nil }
func (e *maxDimCheckingEngine) Recognize(_ context.Context, img image.Image) (ocr.Result, error) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	e.seenSizes = append(e.seenSizes, image.Pt(w, h))
	if w > e.maxDim || h > e.maxDim {
		return ocr.Result{}, context.DeadlineExceeded
	}
	return ocr.Result{
		Backend: "check",
		Text:    "ok",
		Lines: []ocr.Line{{
			Text:  "ok",
			Rect:  image.Rect(w/4, h/4, w/2, h/2),
			Words: []ocr.Word{{Text: "ok", Rect: image.Rect(w/4, h/4, w/2, h/2)}},
		}},
	}, nil
}

func TestScanROIDarkModeAnd4KRespectMaxDimension(t *testing.T) {
	const maxDim = 2600

	// 1. Dark 1920x1080 Recovery screen: menu_bar + terminal get dark-text padding
	//    and must still remain <= 2600px wide for Windows OCR.
	dark1080 := image.NewRGBA(image.Rect(0, 0, 1920, 1080))
	fillRect(dark1080, dark1080.Bounds(), color.RGBA{20, 20, 24, 255})
	eng := &maxDimCheckingEngine{maxDim: maxDim}
	loc := NewLocalLocator(eng)
	for _, roi := range []string{"menu_bar", "terminal", "login_band", "action_bar"} {
		if _, err := loc.ScanROI(context.Background(), dark1080, roi, nil); err != nil {
			t.Fatalf("dark 1080p ScanROI(%q) failed (maxDim exceeded): %v (sizes=%v)", roi, err, eng.seenSizes)
		}
	}

	// 2. 2K HiDPI (2560x1440 / 2560x1600) dark screen: scaleCap=2552 gives scale=0.997,
	//    which must NOT bypass maxDim via the [0.99, 1.01] fast-path (2560+48=2608 > 2600).
	for _, h := range []int{1440, 1600} {
		dark2K := image.NewRGBA(image.Rect(0, 0, 2560, h))
		fillRect(dark2K, dark2K.Bounds(), color.RGBA{20, 20, 24, 255})
		eng2K := &maxDimCheckingEngine{maxDim: maxDim}
		loc2K := NewLocalLocator(eng2K)
		for _, roi := range []string{"menu_bar", "terminal", "login_band", "action_bar"} {
			if _, err := loc2K.ScanROI(context.Background(), dark2K, roi, nil); err != nil {
				t.Fatalf("dark 2560x%d ScanROI(%q) exceeded maxDim=%d: %v (sizes=%v)", h, roi, maxDim, err, eng2K.seenSizes)
			}
		}
	}

	// 3. 4K HiDPI (3840x2160) dark screen: must downscale <= 2600px (including action_bar)
	//    and map hit rects back inside the 4K ROI bounds.
	dark4K := image.NewRGBA(image.Rect(0, 0, 3840, 2160))
	fillRect(dark4K, dark4K.Bounds(), color.RGBA{18, 18, 22, 255})
	eng4K := &maxDimCheckingEngine{maxDim: maxDim}
	loc4K := NewLocalLocator(eng4K)
	for _, roi := range []string{"menu_bar", "body", "action_bar", "terminal"} {
		sc, err := loc4K.ScanROI(context.Background(), dark4K, roi, nil)
		if err != nil {
			t.Fatalf("4K ScanROI(%q) failed: %v (sizes=%v)", roi, err, eng4K.seenSizes)
		}
		if len(sc.Lines) != 1 || !sc.Lines[0].Rect.In(sc.ROI) {
			t.Fatalf("4K ScanROI(%q) mapped rect %v outside ROI %v", roi, sc.Lines, sc.ROI)
		}
	}
	if DetectDesktopReady([]ocr.Line{{Text: "Finder File Edit View Go Window Help 12:30"}}, "鍵盤設定輔助程式") {
		t.Fatal("Traditional Chinese Keyboard Setup Assistant must block desktop-ready")
	}
	if DetectDesktopReady([]ocr.Line{{Text: "Finder File Edit View Go Window Help 12:30"}}, "キーボード設定アシスタント") {
		t.Fatal("Japanese Keyboard Setup Assistant must block desktop-ready")
	}
}

func fillRect(img *image.RGBA, r image.Rectangle, c color.RGBA) {
	r = r.Intersect(img.Bounds())
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			img.SetRGBA(x, y, c)
		}
	}
}

func TestDetectInputFieldNearLabelRejectsUniformBackgroundAndAcceptsFields(t *testing.T) {
	labelRect := image.Rect(300, 300, 420, 326)

	// 1. Uniform light-mode window background must return ok=false (prevents blind clicks/TypeSecret).
	blankLight := image.NewRGBA(image.Rect(0, 0, 1000, 600))
	fillRect(blankLight, blankLight.Bounds(), color.RGBA{236, 236, 236, 255})
	if _, _, ok := DetectInputFieldNearLabel(blankLight, labelRect); ok {
		t.Fatal("uniform light background must NOT be detected as an input field")
	}

	// 2. Uniform dark-mode window background must return ok=false.
	blankDark := image.NewRGBA(image.Rect(0, 0, 1000, 600))
	fillRect(blankDark, blankDark.Bounds(), color.RGBA{32, 32, 34, 255})
	if _, _, ok := DetectInputFieldNearLabel(blankDark, labelRect); ok {
		t.Fatal("uniform dark background must NOT be detected as an input field")
	}

	// 3. Light-mode bordered white input box to the right of label -> ok=true.
	lightForm := image.NewRGBA(image.Rect(0, 0, 1000, 600))
	fillRect(lightForm, lightForm.Bounds(), color.RGBA{236, 236, 236, 255})
	fillRect(lightForm, image.Rect(440, 299, 680, 327), color.RGBA{185, 185, 185, 255})
	fillRect(lightForm, image.Rect(441, 300, 679, 326), color.RGBA{255, 255, 255, 255})
	if pt, rect, ok := DetectInputFieldNearLabel(lightForm, labelRect); !ok || !pt.In(rect) {
		t.Fatalf("expected light-mode input field ok=true, got ok=%v pt=%v rect=%v", ok, pt, rect)
	}

	// 4. Dark-mode bordered input box to the right of label -> ok=true.
	darkForm := image.NewRGBA(image.Rect(0, 0, 1000, 600))
	fillRect(darkForm, darkForm.Bounds(), color.RGBA{30, 30, 32, 255})
	fillRect(darkForm, image.Rect(440, 299, 680, 327), color.RGBA{92, 92, 96, 255})
	fillRect(darkForm, image.Rect(441, 300, 679, 326), color.RGBA{56, 56, 60, 255})
	if pt, rect, ok := DetectInputFieldNearLabel(darkForm, labelRect); !ok || !pt.In(rect) {
		t.Fatalf("expected dark-mode input field ok=true, got ok=%v pt=%v rect=%v", ok, pt, rect)
	}
}
