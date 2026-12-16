//go:build windows

package sessionoverlay

import (
	"math"
	"strings"
	"sync"

	"github.com/Nwflower/reims-go/pkg/winui"
)

type rgba struct {
	r, g, b uint8
}

type scriptKind uint8

const (
	scriptLatn scriptKind = iota
	scriptHans
	scriptHant
	scriptJpan
	scriptKore
)

func scriptForLocale(locale string) scriptKind {
	s := strings.ToLower(strings.TrimSpace(locale))
	switch {
	case s == "zh-tw" || s == "zh-hk" || s == "zh-mo" || strings.HasPrefix(s, "zh-hant"):
		return scriptHant
	case strings.HasPrefix(s, "zh"):
		return scriptHans
	case strings.HasPrefix(s, "ja"):
		return scriptJpan
	case strings.HasPrefix(s, "ko"):
		return scriptKore
	default:
		return scriptLatn
	}
}

func detectCJKScript(texts ...string) scriptKind {
	hasHan := false
	for _, s := range texts {
		for _, r := range s {
			switch {
			case (r >= 0xAC00 && r <= 0xD7AF) || (r >= 0x1100 && r <= 0x11FF):
				return scriptKore
			case r >= 0x3040 && r <= 0x30FF:
				return scriptJpan
			case (r >= 0x4E00 && r <= 0x9FFF) || (r >= 0x3400 && r <= 0x4DBF) || (r >= 0xF900 && r <= 0xFAFF):
				hasHan = true
			}
		}
	}
	if hasHan {
		return scriptHans
	}
	return scriptLatn
}

// scriptForState picks the typography script from st.Locale and falls back to
// inspecting rendered text when Locale is unresolved (e.g. "auto" or "") or
// Latin while displaying CJK text, preventing Windows DirectWrite from mixing
// Japanese Yu Gothic and Chinese Microsoft YaHei glyphs in the same word.
func scriptForState(st State) scriptKind {
	if sk := scriptForLocale(st.Locale); sk != scriptLatn {
		return sk
	}
	return detectCJKScript(st.StepText, st.Title, st.StatusLine, st.PauseLabel, st.ResumeLabel, st.StopLabel, st.CloseLabel, st.CollapseLabel)
}

type fontKey struct {
	dpi    int32
	script scriptKind
}

type islandFontSet struct {
	compactTitle uintptr
	title        uintptr
	stepBadge    uintptr
	stepText     uintptr
	status       uintptr
	btn          uintptr
}

var (
	fontProbeOnce sync.Once
	scriptFaces   = map[scriptKind]string{
		scriptLatn: "Segoe UI",
		scriptHans: "Microsoft YaHei UI",
		scriptHant: "Microsoft JhengHei UI",
		scriptJpan: "Yu Gothic UI",
		scriptKore: "Malgun Gothic",
	}
	fontCacheMu sync.Mutex
	fontCache   = map[fontKey]islandFontSet{}
)

func probeFontFamilies() {
	fontProbeOnce.Do(func() {
		dc, _, _ := procGetDC.Call(0)
		if dc == 0 {
			return
		}
		defer procReleaseDC.Call(0, dc)
		pick := func(sk scriptKind, candidates []string) {
			if chosen := winui.PickFontFamily(dc, candidates, ""); chosen != "" {
				scriptFaces[sk] = chosen
			}
		}
		pick(scriptLatn, []string{"Segoe UI Variable Text", "Segoe UI"})
		pick(scriptHans, []string{
			"PingFang SC Medium", "PingFang SC", "HarmonyOS Sans SC", "MiSans",
			"Noto Sans SC Medium", "Noto Sans SC", "Source Han Sans CN Medium", "Source Han Sans CN",
			"Microsoft YaHei UI", "Segoe UI",
		})
		pick(scriptHant, []string{
			"PingFang TC", "Noto Sans TC", "Source Han Sans TC",
			"Microsoft JhengHei UI", "Microsoft JhengHei", "Microsoft YaHei UI", "Segoe UI",
		})
		pick(scriptJpan, []string{
			"Hiragino Sans", "Noto Sans JP", "BIZ UDPGothic",
			"Yu Gothic UI", "Meiryo UI", "Meiryo", "Microsoft YaHei UI", "Segoe UI",
		})
		pick(scriptKore, []string{
			"Apple SD Gothic Neo", "Noto Sans KR", "Malgun Gothic", "Segoe UI",
		})
	})
}

func isWeightJumpCJK(face string) bool {
	switch face {
	case "Microsoft YaHei UI", "Microsoft YaHei", "Microsoft JhengHei UI", "Microsoft JhengHei", "Yu Gothic UI", "Meiryo UI", "Meiryo", "Malgun Gothic":
		return true
	default:
		return false
	}
}

func makeAAFont(face string, px float64, dpi, weight int32) uintptr {
	return winui.CreateFont(face, px, dpi, weight, winui.FontQualityAntialiased)
}

func getIslandFonts(dpi int32, script scriptKind) islandFontSet {
	if dpi < 96 {
		dpi = 96
	}
	probeFontFamilies()
	key := fontKey{dpi: dpi, script: script}
	fontCacheMu.Lock()
	defer fontCacheMu.Unlock()
	if fs, ok := fontCache[key]; ok {
		return fs
	}
	face := scriptFaces[script]
	if face == "" {
		face = scriptFaces[scriptLatn]
	}
	medWeight := int32(550)
	titleWeight := int32(600)
	if isWeightJumpCJK(face) {
		medWeight = 400
		titleWeight = 600
	}
	fs := islandFontSet{
		compactTitle: makeAAFont(face, 12.5, dpi, medWeight),
		title:        makeAAFont(face, 13.5, dpi, titleWeight),
		stepBadge:    makeAAFont(face, 10.5, dpi, titleWeight),
		stepText:     makeAAFont(face, 12.5, dpi, titleWeight),
		status:       makeAAFont(face, 12.0, dpi, 400),
		btn:          makeAAFont(face, 12.5, dpi, medWeight),
	}
	fontCache[key] = fs
	return fs
}

func measureLineWidthDC(dc, font uintptr, text string) int32 {
	return winui.MeasureTextWidth(dc, font, text)
}

func wrapStatusLines(dc, font uintptr, text string, maxW int32, maxLines int) []string {
	text = strings.TrimSpace(text)
	return winui.WrapLines(dc, font, text, maxW, winui.WrapOptions{
		MaxLines:                maxLines,
		KeepRemainderOnLastLine: true,
	})
}

// drawAlphaText renders anti-aliased text via the grayscale scratch DIB and
// composites it onto the premultiplied BGRA target canvas with accurate alpha.
func (s *dibSurface) drawAlphaText(scratch *dibSurface, screenDC, font uintptr, text string, dst rect2i, flags uintptr, col rgba, alpha float64) {
	if text == "" || alpha <= 0.005 || dst.width() <= 0 || dst.height() <= 0 || font == 0 {
		return
	}
	w := dst.width()
	h := dst.height()
	if !scratch.ensure(screenDC, max(scratch.w, w), max(scratch.h, h)) {
		return
	}
	// Clear only the exact sub-rect we are about to draw into.
	sw := int(scratch.w)
	for row := 0; row < int(h); row++ {
		off := row * sw * 4
		clear(scratch.bits[off : off+int(w)*4])
	}

	oldFont, _, _ := procSelectObject.Call(scratch.hdc, font)
	_, _, _ = procSetBkMode.Call(scratch.hdc, transparent)
	_, _, _ = procSetTextColor.Call(scratch.hdc, rgb(255, 255, 255))
	localRect := winRect{Left: 0, Top: 0, Right: w, Bottom: h}
	drawWinText(scratch.hdc, text, &localRect, flags|dtNoPrefix)
	_, _, _ = procSelectObject.Call(scratch.hdc, oldFont)
	_, _, _ = procGdiFlush.Call()

	for row := 0; row < int(h); row++ {
		dy := int(dst.Top) + row
		if dy < 0 || dy >= int(s.h) {
			continue
		}
		srcRowOff := row * sw * 4
		for colX := 0; colX < int(w); colX++ {
			dx := int(dst.Left) + colX
			if dx < 0 || dx >= int(s.w) {
				continue
			}
			// Grayscale AA writes identical luminance to R/G/B on black background.
			lum := scratch.bits[srcRowOff+colX*4+2]
			if lum == 0 {
				continue
			}
			// Slight stem-weight lift (gamma 0.86) improves crispness of light glyphs on dark glass.
			cov := math.Pow(float64(lum)/255.0, 0.86)
			s.blendPixel(dx, dy, col, cov*alpha)
		}
	}
}
