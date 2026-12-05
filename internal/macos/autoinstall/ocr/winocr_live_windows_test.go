//go:build windows

package ocr

import (
	"context"
	"image"
	"image/color"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

func renderGDITestCanvas(t *testing.T, w, h int, bg color.RGBA, drawItems []struct {
	Text  string
	X, Y  int32
	W, H  int32
	Size  int32
	Color color.RGBA
	BgBox *color.RGBA
}) *image.RGBA {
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
	if hdc == 0 {
		t.Fatal("CreateCompatibleDC failed")
	}
	defer procDeleteDC.Call(hdc)

	bi := bmi{Header: bmiHeader{
		Size:     uint32(unsafe.Sizeof(bmiHeader{})),
		Width:    int32(w),
		Height:   -int32(h),
		Planes:   1,
		BitCount: 32,
	}}
	var bits unsafe.Pointer
	hbm, _, _ := procCreateDIBSection.Call(hdc, uintptr(unsafe.Pointer(&bi)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if hbm == 0 || bits == nil {
		t.Fatal("CreateDIBSection failed")
	}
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

	procSetBkMode.Call(hdc, 1) // TRANSPARENT
	fontName, _ := syscall.UTF16PtrFromString("Microsoft YaHei UI")

	for _, it := range drawItems {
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
		procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(&u16[0])), uintptr(len(u16)-1), uintptr(unsafe.Pointer(&r)), 0x24) // DT_VCENTER|DT_SINGLELINE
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

func TestWinOCRLiveRecognitionAndLatency(t *testing.T) {
	langs, maxDim, err := ListWinOCRLanguages()
	if err != nil {
		t.Fatalf("ListWinOCRLanguages failed: %v", err)
	}
	if len(langs) == 0 {
		t.Skip("no Windows.Media.Ocr language packs installed on this host")
	}
	if maxDim < 2000 {
		t.Fatalf("unexpected MaxImageDimension = %d", maxDim)
	}
	t.Logf("WinRT OcrEngine languages=%v maxDim=%d", langs, maxDim)

	eng, err := NewWinOCREngine(langs[0])
	if err != nil {
		t.Fatalf("NewWinOCREngine(%q) failed: %v", langs[0], err)
	}
	defer eng.Close()

	canvas := renderGDITestCanvas(t, 1280, 720, color.RGBA{245, 245, 247, 255}, []struct {
		Text  string
		X, Y  int32
		W, H  int32
		Size  int32
		Color color.RGBA
		BgBox *color.RGBA
	}{
		{Text: "Select Your Country or Region", X: 260, Y: 140, W: 760, H: 60, Size: 38, Color: color.RGBA{24, 24, 28, 255}},
		{Text: "选择国家或地区", X: 260, Y: 230, W: 500, H: 60, Size: 36, Color: color.RGBA{24, 24, 28, 255}},
		{Text: "Continue", X: 820, Y: 560, W: 220, H: 52, Size: 30, Color: color.RGBA{20, 20, 24, 255}},
		{Text: "继续", X: 620, Y: 560, W: 160, H: 52, Size: 30, Color: color.RGBA{20, 20, 24, 255}},
	})

	// Warm-up call
	res, err := eng.Recognize(context.Background(), canvas)
	if err != nil {
		t.Fatalf("Recognize warm-up failed: %v", err)
	}
	// Timed steady-state call
	start := time.Now()
	res, err = eng.Recognize(context.Background(), canvas)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Recognize steady-state failed: %v", err)
	}
	t.Logf("WinRT OCR elapsed=%v text=%q lines=%d", elapsed, res.Text, len(res.Lines))

	compact := strings.ReplaceAll(strings.ToLower(res.Text), " ", "")
	if !strings.Contains(compact, "country") || !strings.Contains(compact, "continue") {
		t.Fatalf("expected 'Country' and 'Continue' in OCR result, got %q", res.Text)
	}
	if strings.HasPrefix(strings.ToLower(langs[0]), "zh") && (!strings.Contains(compact, "选择国家") || !strings.Contains(compact, "继续")) {
		t.Fatalf("expected Chinese text in zh-Hans OCR result, got %q", res.Text)
	}
	if len(res.Lines) < 2 {
		t.Fatalf("expected at least 2 OCR lines with bounding rects, got %+v", res.Lines)
	}
	for _, ln := range res.Lines {
		if ln.Rect.Empty() {
			t.Fatalf("line %q has empty bounding rect", ln.Text)
		}
	}
	if elapsed > 300*time.Millisecond {
		t.Logf("note: steady-state WinRT OCR took %v (target <=150ms on normal load)", elapsed)
	}
}
