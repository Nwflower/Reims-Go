//go:build windows

package sessionoverlay

import "strings"

type renderParams struct {
	state       State
	layout      islandLayout
	statusLines []string
	fonts       islandFontSet
	dw          *dwriteEngine
	hoverZone   hitZone
	pressedZone hitZone
	breath      float64
	pulse       float64
	baseCache   *islandBaseCache
}

func shiftRect(r rect2i, dx, dy int32) rect2i {
	return rect2i{Left: r.Left + dx, Top: r.Top + dy, Right: r.Right + dx, Bottom: r.Bottom + dy}
}

type pillVisual struct {
	topFill rgba
	botFill rgba
	fillA   float64
	border  rgba
	borderA float64
	fg      rgba
	topHi   float64
}

func buttonStyle(kind string, hovered, pressed bool) pillVisual {
	switch kind {
	case "resume":
		// Crisp macOS Tahoe Apple System Blue primary CTA (--accent #007aff).
		v := pillVisual{
			topFill: rgba{10, 130, 255},
			botFill: rgba{0, 114, 240},
			fillA:   1.0,
			border:  rgba{0, 94, 196},
			borderA: 0.18,
			fg:      rgba{255, 255, 255},
			topHi:   0.14,
		}
		if pressed {
			v.topFill = rgba{0, 96, 204}
			v.botFill = rgba{0, 88, 192}
			v.borderA = 0.22
			v.topHi = 0.02
		} else if hovered {
			v.topFill = rgba{0, 116, 245}
			v.botFill = rgba{0, 102, 224}
			v.borderA = 0.22
			v.topHi = 0.16
		}
		return v
	case "pause", "close":
		// Lightweight borderless tonal macOS secondary button (#F2F3F7).
		v := pillVisual{
			topFill: rgba{244, 245, 248},
			botFill: rgba{239, 241, 245},
			fillA:   1.0,
			border:  rgba{15, 23, 42},
			borderA: 0.055,
			fg:      rgba{29, 29, 31}, // --text #1d1d1f
			topHi:   0,
		}
		if pressed {
			v.topFill = rgba{223, 226, 234}
			v.botFill = rgba{220, 223, 232}
			v.borderA = 0.09
			v.fg = rgba{17, 17, 19}
		} else if hovered {
			v.topFill = rgba{235, 237, 242}
			v.botFill = rgba{231, 234, 240}
			v.borderA = 0.08
			v.fg = rgba{17, 17, 19}
		}
		return v
	default: // stop
		// Soft macOS light-mode crimson-tinted pill (--danger-soft / --danger-text).
		v := pillVisual{
			topFill: rgba{255, 241, 240},
			botFill: rgba{255, 235, 234},
			fillA:   1.0,
			border:  rgba{215, 0, 21},
			borderA: 0.08,
			fg:      rgba{215, 0, 21}, // --danger-text #d70015
			topHi:   0,
		}
		if pressed {
			v.topFill = rgba{224, 45, 34}
			v.botFill = rgba{208, 34, 24}
			v.border = rgba{184, 20, 14}
			v.borderA = 0.24
			v.fg = rgba{255, 255, 255}
			v.topHi = 0.06
		} else if hovered {
			v.topFill = rgba{255, 229, 227}
			v.botFill = rgba{255, 222, 220}
			v.border = rgba{215, 0, 21}
			v.borderA = 0.18
			v.fg = rgba{194, 0, 18}
		}
		return v
	}
}

type textDrawItem struct {
	style    textStyle
	text     string
	dst      rect2i
	align    uint32
	maxLines int
	col      rgba
	alpha    float64
	gdiFont  uintptr
	gdiFlags uintptr
}

type islandBaseCacheKey struct {
	state       State
	layout      islandLayout
	hoverZone   hitZone
	pressedZone hitZone
	pulse       float64
}

type islandBaseCache struct {
	surface dibSurface
	key     islandBaseCacheKey
	valid   bool
}

func (c *islandBaseCache) release() {
	c.surface.release()
	c.valid = false
}

func islandBaseCacheKeyFor(p renderParams) islandBaseCacheKey {
	st := p.state
	st.PID = 0
	pulse := p.pulse
	if pulse <= 0.005 {
		pulse = 0
	}
	return islandBaseCacheKey{
		state:       st,
		layout:      p.layout,
		hoverZone:   p.hoverZone,
		pressedZone: p.pressedZone,
		pulse:       pulse,
	}
}

func renderIslandFrame(canvas, scratch *dibSurface, screenDC uintptr, p renderParams) bool {
	l := p.layout
	if !canvas.ensure(screenDC, l.CanvasW, l.CanvasH) {
		return false
	}
	if cache := p.baseCache; cache != nil {
		key := islandBaseCacheKeyFor(p)
		if !cache.valid || cache.key != key || cache.surface.w != l.CanvasW || cache.surface.h != l.CanvasH || len(cache.surface.bits) != len(canvas.bits) {
			if !renderIslandStaticBase(&cache.surface, scratch, screenDC, p) {
				cache.valid = false
				return false
			}
			cache.key = key
			cache.valid = true
		}
		copy(canvas.bits, cache.surface.bits)
	} else if !renderIslandStaticBase(canvas, scratch, screenDC, p) {
		return false
	}

	// Paint the breathing/completed status dot on top of the cached static base so
	// breathing ticks avoid recomputing the SDF shadow/shell and DirectWrite text.
	dotPos := point2i{X: l.PadX + l.DotCenter.X, Y: l.PadTop + l.DotCenter.Y}
	if p.state.Completed {
		canvas.paintCompletedDot(dotPos, l.DPI)
	} else {
		canvas.paintStatusDot(dotPos, l.DPI, p.state.CanResume, p.breath)
	}
	return true
}

func renderIslandStaticBase(canvas, scratch *dibSurface, screenDC uintptr, p renderParams) bool {
	l := p.layout
	if !canvas.ensure(screenDC, l.CanvasW, l.CanvasH) {
		return false
	}
	canvas.clear()

	// 1. Opaque matte-obsidian shell, floating elevation shadow, crisp rim & pulse.
	canvas.paintIslandShell(l, p.state.CanResume, p.pulse)

	ox := l.PadX
	oy := l.PadTop
	script := scriptForState(p.state)

	var textQueue []textDrawItem
	measureTextW := func(style textStyle, gdiFont uintptr, s string) int32 {
		if p.dw != nil {
			if w, ok := p.dw.measureLineWidth(l.DPI, script, style, s); ok && w > 0 {
				return w
			}
		}
		if w := measureLineWidthDC(scratch.hdc, gdiFont, s); w > 0 {
			return w
		}
		return measureLineWidthDC(screenDC, gdiFont, s)
	}

	// 3. Compact pill elements (fades out cleanly during first 35% of expand).
	if l.CompactAlpha > 0.01 {
		a := l.CompactAlpha
		if p.state.InputLocked && l.CompactLockRect.width() > 0 {
			lr := shiftRect(l.CompactLockRect, ox, oy)
			canvas.paintLockIcon(float64(lr.Left+lr.Right)*0.5, float64(lr.Top+lr.Bottom)*0.5, l.DPI, rgba{110, 110, 115}, 0.88*a)
		}
		tr := shiftRect(l.CompactTitleRect, ox, oy)
		titleCol := rgba{29, 29, 31}
		if p.hoverZone == zoneInfo {
			titleCol = rgba{0, 0, 0}
		}
		textQueue = append(textQueue, textDrawItem{
			style: styleCompact, text: compactPrimaryText(p.state), dst: tr,
			align: dwAlignLeading, maxLines: 1, col: titleCol, alpha: 0.98 * a,
			gdiFont: p.fonts.compactTitle, gdiFlags: dtLeft | dtVCenter | dtSingleLine | dtEndEllipsis,
		})

		if l.HasToggle {
			kind := "pause"
			if p.state.CanResume {
				kind = "resume"
			}
			btnR := shiftRect(l.CompactToggleBtn, ox, oy)
			st := buttonStyle(kind, p.hoverZone == zoneToggle, p.pressedZone == zoneToggle)
			canvas.paintTactilePill(btnR, float64(btnR.height())*0.5, st.topFill, st.botFill, st.fillA*a, st.border, st.borderA*a, st.topHi*a)
			bcx := float64(btnR.Left+btnR.Right) * 0.5
			bcy := float64(btnR.Top+btnR.Bottom) * 0.5
			if p.state.CanResume {
				canvas.paintPlayIcon(bcx, bcy, l.DPI, st.fg, a)
			} else {
				canvas.paintPauseIcon(bcx, bcy, l.DPI, st.fg, a)
			}
		}

		stopR := shiftRect(l.CompactStopBtn, ox, oy)
		stopKind := "stop"
		if p.state.Completed {
			stopKind = "close"
		}
		st := buttonStyle(stopKind, p.hoverZone == zoneStop, p.pressedZone == zoneStop)
		canvas.paintTactilePill(stopR, float64(stopR.height())*0.5, st.topFill, st.botFill, st.fillA*a, st.border, st.borderA*a, st.topHi*a)
		if p.state.Completed {
			canvas.paintCloseIcon(float64(stopR.Left+stopR.Right)*0.5, float64(stopR.Top+stopR.Bottom)*0.5, l.DPI, st.fg, a)
		} else {
			canvas.paintStopIcon(float64(stopR.Left+stopR.Right)*0.5, float64(stopR.Top+stopR.Bottom)*0.5, l.DPI, st.fg, a)
		}
	}

	// 4. Expanded light macOS card elements (fades in smoothly during 42..100%).
	if l.ExpandedAlpha > 0.01 {
		a := l.ExpandedAlpha

		// Row 1: Subtle Apple grey session meta label + borderless lock glyph + ghost fold button.
		titleR := shiftRect(l.ExpandedTitleRect, ox, oy)
		textQueue = append(textQueue, textDrawItem{
			style: styleMeta, text: p.state.Title, dst: titleR,
			align: dwAlignLeading, maxLines: 1, col: rgba{110, 110, 115}, alpha: 0.96 * a,
			gdiFont: p.fonts.status, gdiFlags: dtLeft | dtVCenter | dtSingleLine | dtEndEllipsis,
		})

		if p.state.InputLocked && l.ExpandedLockBadge.width() > 0 {
			badgeR := shiftRect(l.ExpandedLockBadge, ox, oy)
			lockCol := rgba{142, 142, 147}
			lockA := 0.90 * a
			if p.pulse > 0.05 {
				lockCol = rgba{217, 119, 6}
				lockA = a
			}
			canvas.paintLockIcon(float64(badgeR.Left+badgeR.Right)*0.5, float64(badgeR.Top+badgeR.Bottom)*0.5, l.DPI, lockCol, lockA)
		}

		if l.ExpandedFoldBtn.width() > 0 {
			foldR := shiftRect(l.ExpandedFoldBtn, ox, oy)
			iconCol := rgba{110, 110, 115}
			if p.pressedZone == zoneFold {
				canvas.paintTactilePill(foldR, float64(foldR.height())*0.5, rgba{228, 231, 238}, rgba{224, 227, 235}, a, rgba{15, 23, 42}, 0.06*a, 0)
				iconCol = rgba{29, 29, 31}
			} else if p.hoverZone == zoneFold {
				canvas.paintTactilePill(foldR, float64(foldR.height())*0.5, rgba{240, 242, 246}, rgba{236, 238, 243}, a, rgba{15, 23, 42}, 0.04*a, 0)
				iconCol = rgba{29, 29, 31}
			}
			canvas.paintFoldIcon(float64(foldR.Left+foldR.Right)*0.5, float64(foldR.Top+foldR.Bottom)*0.5, l.DPI, iconCol, a)
		}

		// Row 2: Crisp Apple Ink Hero Step headline (#1D1D1F).
		if l.HasStep && l.ExpandedStepRect.width() > 0 {
			stepR := shiftRect(l.ExpandedStepRect, ox, oy)
			textQueue = append(textQueue, textDrawItem{
				style: styleHero, text: p.state.StepText, dst: stepR,
				align: dwAlignLeading, maxLines: 1, col: rgba{29, 29, 31}, alpha: 0.99 * a,
				gdiFont: p.fonts.title, gdiFlags: dtLeft | dtVCenter | dtSingleLine | dtEndEllipsis,
			})
		}

		// Row 3: Clean Apple Secondary Grey detail (up to 2 lines).
		if l.HasStatus && strings.TrimSpace(p.state.StatusLine) != "" {
			statusBase := shiftRect(l.ExpandedStatusRect, ox, oy)
			if p.dw != nil && p.dw.ensureInit() {
				textQueue = append(textQueue, textDrawItem{
					style: styleStatus, text: strings.TrimSpace(p.state.StatusLine), dst: statusBase,
					align: dwAlignLeading, maxLines: 2, col: rgba{110, 110, 115}, alpha: 0.96 * a,
					gdiFont: p.fonts.status, gdiFlags: dtLeft | dtVCenter | dtSingleLine | dtEndEllipsis,
				})
			} else {
				lineH := scaleDP(l.DPI, 18)
				for idx, line := range p.statusLines {
					if idx >= 2 {
						break
					}
					lr := rect2i{
						Left:   statusBase.Left,
						Top:    statusBase.Top + int32(idx)*lineH,
						Right:  statusBase.Right,
						Bottom: statusBase.Top + int32(idx+1)*lineH,
					}
					textQueue = append(textQueue, textDrawItem{
						style: styleStatus, text: line, dst: lr,
						align: dwAlignLeading, maxLines: 1, col: rgba{110, 110, 115}, alpha: 0.96 * a,
						gdiFont: p.fonts.status, gdiFlags: dtLeft | dtVCenter | dtSingleLine | dtEndEllipsis,
					})
				}
			}
		}

		// Row 4: Concentric solid matte action buttons (icon + label).
		if l.HasToggle {
			kind := "pause"
			label := p.state.PauseLabel
			if p.state.CanResume {
				kind = "resume"
				label = p.state.ResumeLabel
			}
			btnR := shiftRect(l.ExpandedToggleBtn, ox, oy)
			if item, ok := paintExpandedActionButton(canvas, btnR, kind, label, p.fonts.btn, l.DPI, p.hoverZone == zoneToggle, p.pressedZone == zoneToggle, a, measureTextW); ok {
				textQueue = append(textQueue, item)
			}
		}
		stopR := shiftRect(l.ExpandedStopBtn, ox, oy)
		stopKind := "stop"
		stopLabel := p.state.StopLabel
		if p.state.Completed {
			stopKind = "close"
			stopLabel = p.state.CloseLabel
		}
		if item, ok := paintExpandedActionButton(canvas, stopR, stopKind, stopLabel, p.fonts.btn, l.DPI, p.hoverZone == zoneStop, p.pressedZone == zoneStop, a, measureTextW); ok {
			textQueue = append(textQueue, item)
		}
	}

	// 5. Render all queued text through Direct2D + DirectWrite in one crisp pass
	// (automatically falling back to grayscale GDI DIB compositing if unavailable).
	usedDWrite := false
	if p.dw != nil && len(textQueue) > 0 && p.dw.beginSurface(canvas) {
		usedDWrite = true
		for _, it := range textQueue {
			if !p.dw.drawText(l.DPI, script, it.style, it.text, it.dst, it.align, it.maxLines, it.col, it.alpha) {
				usedDWrite = false
				break
			}
		}
		if !p.dw.endSurface() {
			usedDWrite = false
		}
	}
	if !usedDWrite {
		for _, it := range textQueue {
			canvas.drawAlphaText(scratch, screenDC, it.gdiFont, it.text, it.dst, it.gdiFlags, it.col, it.alpha)
		}
	}

	return true
}

func paintExpandedActionButton(
	canvas *dibSurface,
	btnR rect2i,
	kind, label string,
	gdiFont uintptr,
	dpi int32,
	hovered, pressed bool,
	alpha float64,
	measureW func(textStyle, uintptr, string) int32,
) (textDrawItem, bool) {
	st := buttonStyle(kind, hovered, pressed)
	btnRadius := scaleDPF(dpi, 8)
	canvas.paintTactilePill(btnR, btnRadius, st.topFill, st.botFill, st.fillA*alpha, st.border, st.borderA*alpha, st.topHi*alpha)

	iconW := scaleDP(dpi, 10)
	gap := scaleDP(dpi, 7)
	textW := measureW(styleBtn, gdiFont, label)
	maxTextW := max(int32(0), btnR.width()-scaleDP(dpi, 20)-iconW-gap)
	if textW > maxTextW {
		textW = maxTextW
	}
	groupW := iconW + gap + textW
	startX := btnR.Left + (btnR.width()-groupW)/2
	midY := float64(btnR.Top+btnR.Bottom) * 0.5
	iconCX := float64(startX) + float64(iconW)*0.5

	switch kind {
	case "resume":
		canvas.paintPlayIcon(iconCX, midY, dpi, st.fg, alpha)
	case "pause":
		canvas.paintPauseIcon(iconCX, midY, dpi, st.fg, alpha)
	case "close":
		canvas.paintCloseIcon(iconCX, midY, dpi, st.fg, alpha)
	default:
		canvas.paintStopIcon(iconCX, midY, dpi, st.fg, alpha)
	}

	textR := rect2i{
		Left:   startX + iconW + gap,
		Top:    btnR.Top,
		Right:  min(btnR.Right-scaleDP(dpi, 8), startX+iconW+gap+textW+scaleDP(dpi, 6)),
		Bottom: btnR.Bottom,
	}
	return textDrawItem{
		style: styleBtn, text: label, dst: textR,
		align: dwAlignLeading, maxLines: 1, col: st.fg, alpha: alpha,
		gdiFont: gdiFont, gdiFlags: dtLeft | dtVCenter | dtSingleLine | dtEndEllipsis,
	}, true
}
