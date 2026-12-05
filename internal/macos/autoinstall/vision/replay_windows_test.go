//go:build windows

package vision

import (
	"context"
	"image"
	"image/color"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/Nwflower/reims-go/internal/macos/autoinstall/ocr"
	"github.com/Nwflower/reims-go/internal/macos/autoinstall/rules"
)

type gdiDrawItem struct {
	Text  string
	X, Y  int32
	W, H  int32
	Size  int32
	Color color.RGBA
	BgBox *color.RGBA
}

func renderReplayFrame(t *testing.T, w, h int, bg color.RGBA, items []gdiDrawItem) *image.RGBA {
	t.Helper()
	gdi32 := syscall.NewLazyDLL("gdi32.dll")
	user32 := syscall.NewLazyDLL("user32.dll")
	procCreateCompatibleDC := gdi32.NewProc("CreateCompatibleDC")
	procDeleteDC := gdi32.NewProc("DeleteDC")
	procCreateDIBSection := gdi32.NewProc("CreateDIBSection")
	procSelectObject := gdi32.NewProc("SelectObject")
	procDeleteObject := gdi32.NewProc("DeleteObject")
	procCreateSolidBrush := gdi32.NewProc("CreateSolidBrush")
	procCreateFontW := gdi32.NewProc("CreateFontW")
	procSetBkMode := gdi32.NewProc("SetBkMode")
	procSetTextColor := gdi32.NewProc("SetTextColor")
	procFillRect := user32.NewProc("FillRect")
	procDrawTextW := user32.NewProc("DrawTextW")

	type rect struct{ L, T, R, B int32 }
	type bmiHeader struct {
		Size          uint32
		Width         int32
		Height        int32
		Planes        uint16
		BitCount      uint16
		Compression   uint32
		SizeImage     uint32
		XPelsPerMeter int32
		YPelsPerMeter int32
		ClrUsed       uint32
		ClrImportant  uint32
	}
	type bmi struct {
		Header bmiHeader
		Colors [1]uint32
	}
	hdc, _, _ := procCreateCompatibleDC.Call(0)
	defer procDeleteDC.Call(hdc)
	bi := bmi{Header: bmiHeader{
		Size: uint32(unsafe.Sizeof(bmiHeader{})), Width: int32(w), Height: -int32(h), Planes: 1, BitCount: 32,
	}}
	var bits unsafe.Pointer
	hbm, _, _ := procCreateDIBSection.Call(hdc, uintptr(unsafe.Pointer(&bi)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	defer procDeleteObject.Call(hbm)
	oldBM, _, _ := procSelectObject.Call(hdc, hbm)
	defer procSelectObject.Call(hdc, oldBM)

	rgb := func(c color.RGBA) uintptr {
		return uintptr(uint32(c.R) | uint32(c.G)<<8 | uint32(c.B)<<16)
	}
	full := rect{0, 0, int32(w), int32(h)}
	bgBr, _, _ := procCreateSolidBrush.Call(rgb(bg))
	procFillRect.Call(hdc, uintptr(unsafe.Pointer(&full)), bgBr)
	procDeleteObject.Call(bgBr)
	procSetBkMode.Call(hdc, 1)
	fontName, _ := syscall.UTF16PtrFromString("Microsoft YaHei UI")

	for _, it := range items {
		r := rect{it.X, it.Y, it.X + it.W, it.Y + it.H}
		if it.BgBox != nil {
			br, _, _ := procCreateSolidBrush.Call(rgb(*it.BgBox))
			procFillRect.Call(hdc, uintptr(unsafe.Pointer(&r)), br)
			procDeleteObject.Call(br)
		}
		hFont, _, _ := procCreateFontW.Call(uintptr(^uint32(it.Size)+1), 0, 0, 0, 500, 0, 0, 0, 1, 0, 0, 5, 0, uintptr(unsafe.Pointer(fontName)))
		oldF, _, _ := procSelectObject.Call(hdc, hFont)
		procSetTextColor.Call(hdc, rgb(it.Color))
		u16, _ := syscall.UTF16FromString(it.Text)
		flags := uintptr(0x24) // DT_VCENTER|DT_SINGLELINE
		if it.BgBox != nil {
			flags |= 0x01 // DT_CENTER
		}
		procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(&u16[0])), uintptr(len(u16)-1), uintptr(unsafe.Pointer(&r)), flags)
		procSelectObject.Call(hdc, oldF)
		procDeleteObject.Call(hFont)
	}

	raw := unsafe.Slice((*byte)(bits), w*h*4)
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			off := (y*w + x) * 4
			img.SetRGBA(x, y, color.RGBA{R: raw[off+2], G: raw[off+1], B: raw[off+0], A: 255})
		}
	}
	return img
}

func TestLocalLocatorLiveReplayBlueButtonAndSmallMenuBar(t *testing.T) {
	langs, _, err := ocr.ListWinOCRLanguages()
	if err != nil || len(langs) == 0 {
		t.Skip("Windows.Media.Ocr unavailable on this host")
	}
	eng, err := ocr.NewWinOCREngine(langs[0])
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	loc := NewLocalLocator(eng)

	darkBar := color.RGBA{30, 32, 38, 255}
	accentBlue := color.RGBA{0, 122, 255, 255}
	white := color.RGBA{255, 255, 255, 255}

	// 1920x1080 Recovery frame with small 14px dark top menu bar + #007AFF blue Continue button.
	frame := renderReplayFrame(t, 1920, 1080, color.RGBA{242, 242, 247, 255}, []gdiDrawItem{
		{Text: "Recovery   File   Edit   Utilities   Window   14:20", X: 20, Y: 0, W: 1880, H: 32, Size: 15, Color: white, BgBox: &darkBar},
		{Text: "Reinstall macOS Sequoia", X: 520, Y: 220, W: 880, H: 64, Size: 38, Color: color.RGBA{22, 22, 26, 255}},
		{Text: "Continue", X: 1320, Y: 900, W: 180, H: 46, Size: 22, Color: white, BgBox: &accentBlue},
	})

	start := time.Now()
	barScan, err := loc.ScanROI(context.Background(), frame, "menu_bar", nil)
	if err != nil {
		t.Fatalf("ScanROI(menu_bar): %v", err)
	}
	buttons, err := loc.ScanButtons(context.Background(), frame, "action_bar")
	if err != nil {
		t.Fatalf("ScanButtons(action_bar): %v", err)
	}
	elapsed := time.Since(start)
	t.Logf("Replay menu_bar=%q buttons=%+v total=%v", barScan.Text, buttons, elapsed)

	if !strings.Contains(strings.ToLower(barScan.Text), "utilities") {
		t.Fatalf("2x upscaled menu_bar OCR missed 'Utilities': got %q", barScan.Text)
	}
	if len(buttons) != 1 {
		t.Fatalf("expected 1 blue button in action_bar, got %+v", buttons)
	}
	if !strings.Contains(strings.ToLower(buttons[0].Text), "continue") {
		t.Fatalf("inverted blue button OCR missed 'Continue': got %q", buttons[0].Text)
	}
	if elapsed > 300*time.Millisecond {
		t.Logf("note: combined menu_bar+blue_button localization took %v", elapsed)
	}
}

func TestLocalLocatorLiveReplaySetupAssistantCountryRegionAt39Pct(t *testing.T) {
	langs, _, err := ocr.ListWinOCRLanguages()
	if err != nil || len(langs) == 0 {
		t.Skip("Windows.Media.Ocr unavailable on this host")
	}
	zhLang := ""
	for _, l := range langs {
		if strings.HasPrefix(strings.ToLower(l), "zh-hans") || strings.EqualFold(l, "zh-cn") {
			zhLang = l
			break
		}
	}
	if zhLang == "" {
		t.Skip("Windows.Media.Ocr zh-Hans language pack unavailable on this host")
	}
	eng, err := ocr.NewWinOCREngine(zhLang)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	loc := NewLocalLocator(eng)
	ruleEng, err := rules.LoadEngine(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	whiteCard := color.RGBA{255, 255, 255, 255}
	ink := color.RGBA{29, 29, 31, 255}
	// Reproduce the macOS Sequoia/Tahoe Setup Assistant "选择国家或地区" layout
	// on 1920x1080 where the heading sits below the globe icon around Y=39% (~420px).
	frame := renderReplayFrame(t, 1920, 1080, color.RGBA{18, 118, 178, 255}, []gdiDrawItem{
		{Text: "", X: 556, Y: 238, W: 808, H: 604, Size: 16, Color: ink, BgBox: &whiteCard},
		{Text: "<", X: 580, Y: 264, W: 32, H: 32, Size: 22, Color: color.RGBA{0, 122, 255, 255}},
		{Text: "选择国家或地区", X: 730, Y: 410, W: 300, H: 40, Size: 24, Color: ink},
		{Text: "阿尔巴尼亚", X: 730, Y: 462, W: 280, H: 28, Size: 18, Color: ink},
		{Text: "阿尔及利亚", X: 730, Y: 492, W: 280, H: 28, Size: 18, Color: ink},
	})

	titleScan, err := loc.ScanROI(context.Background(), frame, "title_band", nil)
	if err != nil {
		t.Fatalf("ScanROI(title_band): %v", err)
	}
	bodyScan, err := loc.ScanROI(context.Background(), frame, "body", nil)
	if err != nil {
		t.Fatalf("ScanROI(body): %v", err)
	}
	t.Logf("Replay Setup Assistant title_band=%q body=%q", titleScan.Text, bodyScan.Text)
	rule, ok := ruleEng.MatchScreen("setup_assistant", map[string]string{
		"title_band": titleScan.Text,
		"body":       bodyScan.Text,
		"full":       titleScan.Text + "\n" + bodyScan.Text,
	})
	if !ok || rule.ID != "setup.region" {
		t.Fatalf("expected setup.region match on 39%% Setup Assistant heading, got ok=%v rule=%q title=%q body=%q",
			ok, rule.ID, titleScan.Text, bodyScan.Text)
	}
}
