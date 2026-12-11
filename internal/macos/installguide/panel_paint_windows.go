//go:build windows

package installguide

import (
	"math"
	"unicode/utf16"
	"unsafe"

	"github.com/Nwflower/reims-go/pkg/winui"
)

// paintDialogDC paints the card background, subtle top highlight (--highlight-top),
// and optional 1px footer hairline (--border). On Win11 DWM already renders the
// single outer border + rounded clip + drop shadow, avoiding any double border.
func paintDialogDC(hwnd, dc uintptr) {
	st := getPanelState(hwnd)
	if st == nil {
		return
	}
	pal := paletteFor(st.meta.dark)
	var r rect
	getClientRect.Call(hwnd, uintptr(unsafe.Pointer(&r)))
	brush, _, _ := stockObject.Call(18) // DC_BRUSH

	if st.meta.compact {
		brushColor.Call(dc, pal.surface.colorref())
		fillRect.Call(dc, uintptr(unsafe.Pointer(&r)), brush)
		return
	}

	if st.meta.dwm {
		brushColor.Call(dc, pal.surface.colorref())
		fillRect.Call(dc, uintptr(unsafe.Pointer(&r)), brush)
		if st.meta.dark && r.bottom > 0 {
			topLine := rect{left: 0, top: 0, right: r.right, bottom: 1}
			brushColor.Call(dc, pal.topHighlight.colorref())
			fillRect.Call(dc, uintptr(unsafe.Pointer(&topLine)), brush)
		}
	} else {
		paintRoundedBox(dc, r, dpF(st.dpi, 8), pal.surface, pal.surface, pal.cardBorder, true, pal.topHighlight, st.meta.dark)
	}

	if st.dividerY > 0 && st.dividerY < r.bottom {
		inset := int32(0)
		if !st.meta.dwm {
			inset = 1
		}
		sep := rect{left: inset, top: st.dividerY, right: r.right - inset, bottom: st.dividerY + 1}
		brushColor.Call(dc, pal.divider.colorref())
		fillRect.Call(dc, uintptr(unsafe.Pointer(&sep)), brush)
	}
}

func paintDialogFrame(hwnd uintptr) {
	var ps paintStruct
	dc, _, _ := beginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
	if dc == 0 {
		return
	}
	defer endPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
	paintDialogDC(hwnd, dc)
}

func stageColors(pal palette, tn tone) (rgb, rgb) {
	switch tn {
	case toneOK:
		return pal.okSoft, pal.okText
	case toneWarn:
		return pal.warnSoft, pal.warnText
	case toneDanger:
		return pal.dangerSoft, pal.dangerText
	default:
		return pal.accentSoft, pal.accentLink
	}
}

// The dialog retains real Win32 controls (keyboard navigation, accessible names,
// native click notifications). Only painting is custom, matching tokens.css.
func paintItem(it *drawItem) {
	parent, _, _ := getParent.Call(it.control)
	st := getPanelState(parent)
	if st == nil {
		return
	}
	meta := st.meta
	dpi := st.dpi
	pal := paletteFor(meta.dark)
	fonts := getFonts(dpi, meta.script)

	dc := it.dc
	saved, _, _ := saveDC.Call(dc)
	defer restoreDC.Call(dc, saved)
	bkMode.Call(dc, 1) // TRANSPARENT
	brushColor.Call(dc, pal.surface.colorref())
	brush, _, _ := stockObject.Call(18) // DC_BRUSH
	fillRect.Call(dc, uintptr(unsafe.Pointer(&it.area)), brush)

	r := it.area
	h := r.bottom - r.top
	pressed := it.state&1 != 0
	_, hovered := hoveredControls.Load(it.control)
	btnR := dpF(dpi, 8)   // --r-md
	smallR := dpF(dpi, 6) // --r-sm

	if it.id == idTitle && len(st.titleLines) > 0 {
		selectGDI.Call(dc, fonts.title)
		textColor.Call(dc, pal.text.colorref())
		lineH := st.titleLineH
		if lineH <= 0 {
			lineH = dp(dpi, 22)
		}
		for i, line := range st.titleLines {
			if line == "" {
				continue
			}
			u16 := utf16.Encode([]rune(line))
			if len(u16) == 0 {
				continue
			}
			lr := rect{left: r.left, top: r.top + int32(i)*lineH, right: r.right, bottom: r.top + int32(i+1)*lineH}
			drawText.Call(dc, uintptr(unsafe.Pointer(&u16[0])), uintptr(len(u16)), uintptr(unsafe.Pointer(&lr)), 0x8824)
		}
		return
	}

	if it.id == idBody {
		selectGDI.Call(dc, fonts.body)
		textColor.Call(dc, pal.text2.colorref())
		lineH := st.bodyLineH
		if lineH <= 0 {
			lineH = dp(dpi, 20)
		}
		for i, line := range st.bodyLines {
			if line == "" {
				continue
			}
			u16 := utf16.Encode([]rune(line))
			if len(u16) == 0 {
				continue
			}
			lr := rect{left: r.left, top: r.top + int32(i)*lineH, right: r.right, bottom: r.top + int32(i+1)*lineH}
			drawText.Call(dc, uintptr(unsafe.Pointer(&u16[0])), uintptr(len(u16)), uintptr(unsafe.Pointer(&lr)), 0x8824) // DT_LEFT|DT_VCENTER|DT_SINGLELINE|DT_NOPREFIX|DT_END_ELLIPSIS
		}
		return
	}

	var caption [512]uint16
	n, _, _ := getWindowTextW.Call(it.control, uintptr(unsafe.Pointer(&caption[0])), uintptr(len(caption)))
	if n == 0 {
		return
	}

	flags := uintptr(0x825) // DT_SINGLELINE | DT_VCENTER | DT_CENTER | DT_NOPREFIX
	fg := pal.text
	textRect := r

	switch it.id {
	case idStage:
		selectGDI.Call(dc, fonts.badge)
		pillFill, pillFg := stageColors(pal, meta.stageTone)
		paintRoundedBox(dc, r, float64(h)/2, pal.surface, pillFill, rgb{}, false, rgb{}, false)
		fg = pillFg
		flags = 0x825
	case idTitle:
		selectGDI.Call(dc, fonts.title)
		fg = pal.text
		flags = 0x8824 // left | vcenter | singleline | noprefix | end_ellipsis
	case idInputHint:
		selectGDI.Call(dc, fonts.small)
		fg = pal.text3
		flags = 0x8824
	case idCode:
		selectGDI.Call(dc, fonts.code)
		paintRoundedBox(dc, r, btnR, pal.surface, pal.codeFill, pal.codeBorder, true, rgb{}, false)
		padX := dp(dpi, 12)
		textRect = rect{left: r.left + padX, top: r.top, right: r.right - padX, bottom: r.bottom}
		fg = pal.codeText
		flags = 0x8824
	case idRight:
		selectGDI.Call(dc, fonts.btnBold)
		if it.state&0x0004 != 0 { // ODS_DISABLED
			paintRoundedBox(dc, r, btnR, pal.surface, pal.btnFill, pal.btnBorder, true, rgb{}, false)
			fg = pal.text3
			break
		}
		fill := pal.accent
		if pressed {
			fill = pal.accentPress
		} else if hovered {
			fill = pal.accentHover
		}
		paintRoundedBox(dc, r, btnR, pal.surface, fill, rgb{}, false, pal.accentHighlight, !pressed)
		fg = rgb{255, 255, 255}
	case idLeft, idCancel:
		selectGDI.Call(dc, fonts.btn)
		fill := pal.btnFill
		if pressed {
			fill = pal.btnPress
		} else if hovered {
			fill = pal.btnHover
		}
		paintRoundedBox(dc, r, btnR, pal.surface, fill, pal.btnBorder, true, pal.btnHighlight, !pressed)
		fg = pal.text
	case idExtra:
		radius := btnR
		if st.extraStacked {
			selectGDI.Call(dc, fonts.smallMed)
			radius = smallR
		} else {
			selectGDI.Call(dc, fonts.btn)
		}
		fg = pal.text2
		if pressed {
			paintRoundedBox(dc, r, radius, pal.surface, pal.ghostPress, rgb{}, false, rgb{}, false)
			fg = pal.text
		} else if hovered {
			paintRoundedBox(dc, r, radius, pal.surface, pal.ghostHover, rgb{}, false, rgb{}, false)
			fg = pal.text
		}
	case idFold:
		if meta.compact {
			selectGDI.Call(dc, fonts.btn)
			fill := pal.surface
			if pressed {
				fill = pal.btnPress
			} else if hovered {
				fill = pal.btnHover
			}
			if meta.dwm {
				brushColor.Call(dc, fill.colorref())
				fillRect.Call(dc, uintptr(unsafe.Pointer(&r)), brush)
				if meta.dark && !pressed && r.bottom > 0 {
					topLine := rect{left: 0, top: 0, right: r.right, bottom: 1}
					brushColor.Call(dc, pal.topHighlight.colorref())
					fillRect.Call(dc, uintptr(unsafe.Pointer(&topLine)), brush)
				}
			} else {
				paintRoundedBox(dc, r, btnR, pal.surface, fill, pal.cardBorder, true, pal.topHighlight, meta.dark && !pressed)
			}
			dotD := dp(dpi, 7)
			dotX := r.left + dp(dpi, 11)
			dotY := r.top + (h-dotD)/2
			paintRoundedBox(dc, rect{left: dotX, top: dotY, right: dotX + dotD, bottom: dotY + dotD}, float64(dotD)/2, fill, pal.accent, rgb{}, false, rgb{}, false)
			textRect = rect{left: dotX + dotD + dp(dpi, 7), top: r.top, right: r.right - dp(dpi, 10), bottom: r.bottom}
			flags = 0x824
			fg = pal.text
		} else {
			selectGDI.Call(dc, fonts.smallMed)
			fg = pal.text3
			if pressed {
				paintRoundedBox(dc, r, smallR, pal.surface, pal.ghostPress, rgb{}, false, rgb{}, false)
				fg = pal.text
			} else if hovered {
				paintRoundedBox(dc, r, smallR, pal.surface, pal.ghostHover, rgb{}, false, rgb{}, false)
				fg = pal.text
			}
		}
	case idJump:
		selectGDI.Call(dc, fonts.smallMed)
		if pressed {
			paintRoundedBox(dc, r, smallR, pal.surface, pal.ghostPress, rgb{}, false, rgb{}, false)
		} else if hovered {
			paintRoundedBox(dc, r, smallR, pal.surface, pal.ghostHover, rgb{}, false, rgb{}, false)
		}
		padX := dp(dpi, 8)
		chevW := dp(dpi, 14)
		textRect = rect{left: r.left + padX, top: r.top, right: r.right - padX - chevW, bottom: r.bottom}
		fg = pal.accentLink
		flags = 0x8824
		// Draw subtle trailing chevron aligned optically with cardW - 16px.
		chevCol := pal.text3
		if hovered || pressed {
			chevCol = pal.accentLink
		}
		selectGDI.Call(dc, fonts.title)
		textColor.Call(dc, chevCol.colorref())
		chevRect := rect{left: r.right - padX - chevW, top: r.top - dp(dpi, 1), right: r.right - padX, bottom: r.bottom}
		chev := [1]uint16{'›'}
		drawText.Call(dc, uintptr(unsafe.Pointer(&chev[0])), 1, uintptr(unsafe.Pointer(&chevRect)), 0x826) // DT_RIGHT|DT_VCENTER|DT_SINGLELINE|DT_NOPREFIX
		selectGDI.Call(dc, fonts.smallMed)
	}

	textColor.Call(dc, fg.colorref())
	drawText.Call(dc, uintptr(unsafe.Pointer(&caption[0])), n, uintptr(unsafe.Pointer(&textRect)), flags)
	if it.state&0x10 != 0 && it.state&0x200 == 0 { // ODS_FOCUS without ODS_NOFOCUSRECT
		fr := rect{left: r.left + 3, top: r.top + 3, right: r.right - 3, bottom: r.bottom - 3}
		drawFocusRect.Call(dc, uintptr(unsafe.Pointer(&fr)))
	}
}

// paintRoundedBox renders a mathematically anti-aliased rounded rectangle using
// a signed distance field and blits it via SetDIBitsToDevice (no GDI handles,
// no float-ABI syscalls, smooth corners and 1px hairline borders at any DPI).
func paintRoundedBox(dc uintptr, r rect, radius float64, bg, fill, border rgb, hasBorder bool, hi rgb, hasHighlight bool) {
	w := int(r.right - r.left)
	h := int(r.bottom - r.top)
	if w <= 0 || h <= 0 {
		return
	}
	maxR := math.Min(float64(w), float64(h)) / 2
	if radius > maxR {
		radius = maxR
	}
	if radius < 0 {
		radius = 0
	}

	buf := make([]byte, w*h*4)
	hw := float64(w) / 2
	hh := float64(h) / 2
	borderW := 1.0
	hiRow := 0
	if hasBorder {
		hiRow = 1
	}

	// Precompute corner bounding margin to fast-fill interior spans.
	marginX := int(math.Ceil(radius)) + 2
	marginY := int(math.Ceil(radius)) + 2

	for y := 0; y < h; y++ {
		rowOff := y * w * 4
		fy := float64(y) + 0.5
		inFlatY := y >= marginY && y < h-marginY
		for x := 0; x < w; x++ {
			if inFlatY && x >= marginX && x < w-marginX {
				i := rowOff + x*4
				buf[i] = fill.b
				buf[i+1] = fill.g
				buf[i+2] = fill.r
				continue
			}
			d := winui.RoundedBoxSDF(float64(x)+0.5, fy, hw, hh, hw, hh, radius)
			outerCov := clamp01(0.5 - d)

			col := bg
			if outerCov > 0 {
				inner := fill
				if hasHighlight && y == hiRow {
					if !hasBorder && d <= -0.25 {
						inner = hi
					} else if hasBorder && d <= -1.25 {
						inner = hi
					}
				}
				if hasBorder {
					innerCov := clamp01(0.5 - (d + borderW))
					inner = blendRGB(border, inner, innerCov)
				}
				col = blendRGB(bg, inner, outerCov)
			}
			i := rowOff + x*4
			buf[i] = col.b
			buf[i+1] = col.g
			buf[i+2] = col.r
		}
	}

	bmi := bitmapInfoHeader{
		size:     uint32(unsafe.Sizeof(bitmapInfoHeader{})),
		width:    int32(w),
		height:   -int32(h), // top-down
		planes:   1,
		bitCount: 32,
	}
	setDIBitsToDevice.Call(
		dc,
		uintptr(r.left), uintptr(r.top),
		uintptr(w), uintptr(h),
		0, 0,
		0, uintptr(h),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&bmi)),
		0, // DIB_RGB_COLORS
	)
}

func clamp01(v float64) float64 {
	return winui.Clamp01(v)
}
