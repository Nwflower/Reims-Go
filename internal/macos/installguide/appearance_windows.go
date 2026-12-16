package installguide

import (
	"strings"
	"sync"
	"syscall"

	"golang.org/x/sys/windows/registry"

	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/pkg/winui"
)

var (
	gdi      = syscall.NewLazyDLL("gdi32.dll")
	dwmapi   = syscall.NewLazyDLL("dwmapi.dll")
	comctl32 = syscall.NewLazyDLL("comctl32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")

	selectGDI          = gdi.NewProc("SelectObject")
	stockObject        = gdi.NewProc("GetStockObject")
	deleteGDI          = gdi.NewProc("DeleteObject")
	brushColor         = gdi.NewProc("SetDCBrushColor")
	textColor          = gdi.NewProc("SetTextColor")
	bkMode             = gdi.NewProc("SetBkMode")
	setDIBitsToDevice  = gdi.NewProc("SetDIBitsToDevice")
	createRoundRectRgn = gdi.NewProc("CreateRoundRectRgn")
	gdiFlush           = gdi.NewProc("GdiFlush")
	saveDC             = gdi.NewProc("SaveDC")
	restoreDC          = gdi.NewProc("RestoreDC")

	drawText          = user32.NewProc("DrawTextW")
	sendMessage       = user32.NewProc("SendMessageW")
	getParent         = user32.NewProc("GetParent")
	getDlgItem        = user32.NewProc("GetDlgItem")
	fillRect          = user32.NewProc("FillRect")
	drawFocusRect     = user32.NewProc("DrawFocusRect")
	getWindowTextW    = user32.NewProc("GetWindowTextW")
	invalidateRect    = user32.NewProc("InvalidateRect")
	redrawWindow      = user32.NewProc("RedrawWindow")
	trackMouseEvent   = user32.NewProc("TrackMouseEvent")
	loadCursorW       = user32.NewProc("LoadCursorW")
	setCursor         = user32.NewProc("SetCursor")
	setLayeredAttr    = user32.NewProc("SetLayeredWindowAttributes")
	setWindowRgn      = user32.NewProc("SetWindowRgn")
	beginPaint        = user32.NewProc("BeginPaint")
	endPaint          = user32.NewProc("EndPaint")
	getDC             = user32.NewProc("GetDC")
	releaseDC         = user32.NewProc("ReleaseDC")
	dwmSetWindowAttr  = dwmapi.NewProc("DwmSetWindowAttribute")
	setWindowSubclass = comctl32.NewProc("SetWindowSubclass")
	removeSubclass    = comctl32.NewProc("RemoveWindowSubclass")
	defSubclassProc   = comctl32.NewProc("DefSubclassProc")
	rtlMoveMemory     = kernel32.NewProc("RtlMoveMemory")
)

const panelAlpha = 244 // ~95.7% opacity, matching --surface-2 rgba(..., 0.94)

type rgb struct{ r, g, b uint8 }

func (c rgb) colorref() uintptr {
	return uintptr(c.r) | uintptr(c.g)<<8 | uintptr(c.b)<<16
}

func blendRGB(bg, fg rgb, alpha float64) rgb {
	if alpha <= 0 {
		return bg
	}
	if alpha >= 1 {
		return fg
	}
	inv := 1 - alpha
	return rgb{
		r: uint8(float64(bg.r)*inv + float64(fg.r)*alpha + 0.5),
		g: uint8(float64(bg.g)*inv + float64(fg.g)*alpha + 0.5),
		b: uint8(float64(bg.b)*inv + float64(fg.b)*alpha + 0.5),
	}
}

// palette mirrors frontend/src/styles/tokens.css (Light & Dark), pre-composited
// over --surface-2 so native controls match the main Reims-Go window verbatim.
type palette struct {
	surface         rgb
	cardBorder      rgb
	topHighlight    rgb
	divider         rgb
	text            rgb
	text2           rgb
	text3           rgb
	accent          rgb
	accentHover     rgb
	accentPress     rgb
	accentHighlight rgb
	accentLink      rgb
	accentSoft      rgb
	btnFill         rgb
	btnHover        rgb
	btnPress        rgb
	btnBorder       rgb
	btnHighlight    rgb
	ghostHover      rgb
	ghostPress      rgb
	codeFill        rgb
	codeBorder      rgb
	codeText        rgb
	okSoft          rgb
	okText          rgb
	warnSoft        rgb
	warnText        rgb
	dangerSoft      rgb
	dangerText      rgb
}

var lightPalette = palette{
	surface:         rgb{255, 255, 255}, // --surface-2
	cardBorder:      rgb{224, 228, 234}, // --border (~rgba(15,23,42,0.11))
	topHighlight:    rgb{255, 255, 255}, // --highlight-top
	divider:         rgb{235, 237, 240}, // --border (rgba(15,23,42,0.08))
	text:            rgb{29, 29, 31},    // --text #1d1d1f
	text2:           rgb{66, 66, 71},    // --text-2 #424247
	text3:           rgb{110, 110, 115}, // --text-3 #6e6e73
	accent:          rgb{0, 122, 255},   // --accent #007aff
	accentHover:     rgb{0, 107, 230},   // --accent-hover #006be6
	accentPress:     rgb{0, 94, 196},
	accentHighlight: rgb{56, 151, 255},  // inset 0 1px 0 rgba(255,255,255,0.22)
	accentLink:      rgb{0, 102, 214},   // --accent-soft-text #0066d6
	accentSoft:      rgb{227, 240, 255}, // --accent-soft
	btnFill:         rgb{255, 255, 255}, // --surface-card-elevated
	btnHover:        rgb{244, 245, 247}, // --surface-hover
	btnPress:        rgb{235, 237, 240}, // --surface-active
	btnBorder:       rgb{218, 221, 227}, // --border-strong
	btnHighlight:    rgb{255, 255, 255},
	ghostHover:      rgb{243, 245, 247},
	ghostPress:      rgb{234, 236, 240},
	codeFill:        rgb{245, 246, 248}, // --surface-1 #f5f6f8
	codeBorder:      rgb{235, 237, 240}, // --border
	codeText:        rgb{44, 44, 48},    // --text-code #2c2c30
	okSoft:          rgb{227, 249, 231}, // --ok-soft
	okText:          rgb{24, 140, 44},   // --ok-text #188c2c
	warnSoft:        rgb{255, 242, 220}, // --warn-soft
	warnText:        rgb{168, 98, 0},    // --warn-text #a86200
	dangerSoft:      rgb{255, 235, 234}, // --danger-soft
	dangerText:      rgb{215, 0, 21},    // --danger-text #d70015
}

var darkPalette = palette{
	surface:         rgb{36, 37, 43},    // --surface-sidebar / floating dark card #24252b
	cardBorder:      rgb{56, 57, 65},    // --border rgba(255,255,255,0.09)
	topHighlight:    rgb{54, 55, 63},    // --highlight-top rgba(255,255,255,0.08)
	divider:         rgb{52, 53, 61},    // --border rgba(255,255,255,0.08)
	text:            rgb{245, 245, 247}, // --text #f5f5f7
	text2:           rgb{194, 194, 202}, // --text-2 #c2c2ca
	text3:           rgb{146, 146, 156}, // --text-3 #92929c
	accent:          rgb{10, 132, 255},  // --accent #0a84ff
	accentHover:     rgb{36, 146, 255},  // --accent-hover #2492ff
	accentPress:     rgb{0, 112, 224},
	accentHighlight: rgb{64, 159, 255},  // inset 0 1px 0 rgba(255,255,255,0.22)
	accentLink:      rgb{100, 176, 255}, // --accent-soft-text #64b0ff
	accentSoft:      rgb{30, 55, 84},    // --accent-soft
	btnFill:         rgb{47, 48, 55},    // --surface-card-elevated #2f3037
	btnHover:        rgb{57, 58, 66},    // --surface-hover
	btnPress:        rgb{66, 68, 77},    // --surface-active
	btnBorder:       rgb{67, 68, 76},    // --border-strong #43444c
	btnHighlight:    rgb{59, 60, 68},    // inset 0 1px 0 rgba(255,255,255,0.06)
	ghostHover:      rgb{51, 52, 60},    // --surface-hover
	ghostPress:      rgb{61, 62, 71},    // --surface-active
	codeFill:        rgb{27, 28, 33},    // --surface-0 / --surface-input #1b1c21
	codeBorder:      rgb{53, 54, 62},    // --border
	codeText:        rgb{212, 214, 224}, // --text-code #d4d6e0
	okSoft:          rgb{37, 63, 49},    // --ok-soft
	okText:          rgb{48, 209, 88},   // --ok-text #30d158
	warnSoft:        rgb{68, 63, 38},    // --warn-soft
	warnText:        rgb{255, 214, 10},  // --warn-text #ffd60a
	dangerSoft:      rgb{68, 41, 46},    // --danger-soft
	dangerText:      rgb{255, 139, 131}, // --danger-text #ff8b83
}

func paletteFor(dark bool) palette {
	if dark {
		return darkPalette
	}
	return lightPalette
}

func resolveDark(th Theme) bool {
	switch th {
	case ThemeDark:
		return true
	case ThemeLight:
		return false
	default:
		return windowsAppsUseDarkTheme()
	}
}

func windowsAppsUseDarkTheme() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	v, _, err := k.GetIntegerValue("AppsUseLightTheme")
	return err == nil && v == 0
}

type scriptKind uint8

const (
	scriptLatn scriptKind = iota
	scriptHans
	scriptHant
	scriptJpan
	scriptKore
)

func scriptForLocale(loc i18n.Locale) scriptKind {
	s := strings.ToLower(strings.TrimSpace(string(i18n.ResolveLocale(string(loc)))))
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

func (sk scriptKind) isCJK() bool {
	return sk != scriptLatn
}

func dialogBaseFontFace(loc i18n.Locale) string {
	probeFontFamilies()
	if face := scriptFaces[scriptForLocale(loc)]; face != "" {
		return face
	}
	return "Segoe UI"
}

const (
	dialogDark = 1 << iota
	dialogCompact
	dialogDWM
	dialogConfirm
	dialogToneShift   = 4
	dialogScriptShift = 8
)

type dialogMeta struct {
	dark, compact, dwm, isConfirm bool
	stageTone                     tone
	script                        scriptKind
}

type panelState struct {
	meta           dialogMeta
	dpi            int32
	dividerY       int32
	extraStacked   bool
	buttonsStacked bool
	titleLines     []string
	titleLineH     int32
	bodyLines      []string
	bodyLineH      int32
}

var (
	panelStatesMu   sync.RWMutex
	panelStates     = map[uintptr]*panelState{}
	hoveredControls sync.Map
)

func getPanelState(hwnd uintptr) *panelState {
	panelStatesMu.RLock()
	st := panelStates[hwnd]
	panelStatesMu.RUnlock()
	return st
}

func getDialogMeta(hwnd uintptr) dialogMeta {
	if st := getPanelState(hwnd); st != nil {
		return st.meta
	}
	return dialogMeta{}
}

func cleanupPanelState(hwnd uintptr) {
	panelStatesMu.Lock()
	delete(panelStates, hwnd)
	panelStatesMu.Unlock()
}

// DPI scaling helpers (CSS px -> physical window pixels).
func windowDPI(hwnd uintptr) int32 {
	return winui.WindowDPI(hwnd)
}

func dp(dpi, px int32) int32 {
	return winui.ScaleInt(dpi, px)
}

func dpF(dpi int32, px float64) float64 {
	return winui.ScaleFloat(dpi, px)
}

type drawItem struct {
	kind, id, index, action, state uint32
	control, dc                    uintptr
	area                           rect
	data                           uintptr
}

type trackMouseStruct struct {
	size      uint32
	flags     uint32
	hwndTrack uintptr
	hoverTime uint32
}

type paintStruct struct {
	dc        uintptr
	erase     int32
	paintRect rect
	restore   int32
	incUpdate int32
	reserved  [32]byte
}

type bitmapInfoHeader struct {
	size          uint32
	width         int32
	height        int32
	planes        uint16
	bitCount      uint16
	compression   uint32
	sizeImage     uint32
	xPelsPerMeter int32
	yPelsPerMeter int32
	clrUsed       uint32
	clrImportant  uint32
}

type fontKey struct {
	dpi    int32
	script scriptKind
}

type fontSet struct {
	title    uintptr
	body     uintptr
	btn      uintptr
	btnBold  uintptr
	badge    uintptr
	small    uintptr
	smallMed uintptr
	code     uintptr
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
	monoFace = "Consolas"

	fontCacheMu sync.Mutex
	fontCache   = map[fontKey]fontSet{}
)

func probeFontFamilies() {
	fontProbeOnce.Do(func() {
		dc, _, _ := getDC.Call(0)
		if dc == 0 {
			return
		}
		defer releaseDC.Call(0, dc)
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
		if chosen := winui.PickFontFamily(dc, []string{"Cascadia Mono", "JetBrains Mono", "Consolas"}, ""); chosen != "" {
			monoFace = chosen
		}
	})
}

func makeFont(face string, px float64, dpi, weight int32) uintptr {
	return winui.CreateFont(face, px, dpi, weight, winui.FontQualityClearType)
}

func isGDIWeightJumpFont(face string) bool {
	switch face {
	case "Microsoft YaHei UI", "Microsoft YaHei", "Microsoft JhengHei UI", "Microsoft JhengHei", "Yu Gothic UI", "Meiryo UI", "Meiryo", "Malgun Gothic":
		return true
	default:
		return false
	}
}

func getFonts(dpi int32, script scriptKind) fontSet {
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
	medWeight := int32(500)
	// In GDI, traditional Windows CJK UI families jump straight from Regular (400)
	// to Bold (700) at weight 500+, and dense Traditional/Japanese strokes blob
	// at small sizes if forced bold. Keep normal/secondary labels crisp at 400.
	if isGDIWeightJumpFont(face) {
		medWeight = 400
	}
	fs := fontSet{
		title:    makeFont(face, 15, dpi, 600),
		body:     makeFont(face, 13, dpi, 400),
		btn:      makeFont(face, 13, dpi, medWeight),
		btnBold:  makeFont(face, 13, dpi, 600),
		badge:    makeFont(face, 11.5, dpi, 600),
		small:    makeFont(face, 12, dpi, 400),
		smallMed: makeFont(face, 12, dpi, medWeight),
		code:     makeFont(monoFace, 12, dpi, 400),
	}
	fontCache[key] = fs
	return fs
}
