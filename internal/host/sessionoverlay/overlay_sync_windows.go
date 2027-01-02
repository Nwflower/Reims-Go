//go:build windows

package sessionoverlay

import (
	"strings"
	"time"
	"unsafe"

	"github.com/Nwflower/reims-go/internal/host"
)

type ownerDiscovery struct {
	start, next time.Time
	delay       uint32
}

// State messages can arrive faster than WM_TIMER. Gate enumeration itself
// so those messages cannot bypass the discovery cadence.
func (d *ownerDiscovery) probe(now time.Time, pid uint32, find func(uint32) uintptr) uintptr {
	if now.Before(d.next) {
		return 0
	}
	if owner := find(pid); owner != 0 {
		*d = ownerDiscovery{}
		return owner
	}
	if d.start.IsZero() {
		d.start = now
	}
	switch age := now.Sub(d.start); {
	case age < time.Second:
		d.delay = timerDiscoverMs
	case age < 2*time.Second:
		d.delay = 100
	case age < 4*time.Second:
		d.delay = 250
	default:
		d.delay = 500
	}
	d.next = now.Add(time.Duration(d.delay) * time.Millisecond)
	return 0
}

func findOwnerWindow(pid uint32) uintptr {
	if pid == 0 {
		return 0
	}
	return host.FindProcessDisplayWindow([]uint32{pid}, host.DisplayWindowFilter{
		MinWidth:             200,
		MinHeight:            120,
		ExcludeClassPrefixes: []string{"ReimsGoAgent"},
		PreferLargestArea:    true,
	})
}

func (e *entry) isOverlayWindow(h uintptr) bool {
	return h != 0 && (h == e.hwndSelf || h == e.tipHwnd || h == e.shieldHwnd)
}

func (e *entry) isStrictlyAbove(top, bottom uintptr) bool {
	if top == 0 || bottom == 0 {
		return false
	}
	for cur, _, _ := procGetWindow.Call(bottom, gwHwndPrev); cur != 0; cur, _, _ = procGetWindow.Call(cur, gwHwndPrev) {
		if cur == top {
			return true
		}
	}
	return false
}

// insertAfterAboveOwner finds the window immediately above owner in owner's
// Z-order band so SetWindowPos(hwnd, insertAfter, ...) places hwnd strictly
// above owner without stealing focus or covering unrelated foreground apps.
func (e *entry) insertAfterAboveOwner(owner uintptr) (insertAfter uintptr, ownerTopmost bool) {
	ownerEx, _, _ := procGetWindowLongPtr.Call(owner, ^uintptr(19)) // GWL_EXSTYLE = -20
	ownerTopmost = ownerEx&wsExTopmost != 0
	for cur, _, _ := procGetWindow.Call(owner, gwHwndPrev); cur != 0; cur, _, _ = procGetWindow.Call(cur, gwHwndPrev) {
		if e.isOverlayWindow(cur) {
			continue
		}
		exStyle, _, _ := procGetWindowLongPtr.Call(cur, ^uintptr(19))
		if !ownerTopmost && exStyle&wsExTopmost != 0 {
			return 0, false // HWND_TOP of non-topmost band
		}
		return cur, ownerTopmost
	}
	if ownerTopmost {
		return hwndTopmost, true
	}
	return 0, false // HWND_TOP
}

func (e *entry) setOwnedBy(hwnd, owner uintptr) {
	if hwnd != 0 {
		_, _, _ = procSetWindowLongPtr.Call(hwnd, ^uintptr(7), owner)
	}
}

func (e *entry) refreshSystemPrefs(now time.Time) {
	if now.Sub(e.lastPrefCheck) < 2*time.Second {
		return
	}
	e.lastPrefCheck = now
	e.ctrl.reducedMotion = windowsReducedMotion()
}

func (e *entry) measureTextForState(st State, dpi, clientW int32) (titleW int32, statusLineCount int, statusLines []string) {
	keySt := st
	keySt.PID = 0
	if e.measureValid && e.measureDPI == dpi && e.measureClientW == clientW && e.measureState == keySt {
		return e.cachedTitleW, e.cachedStatusCnt, e.cachedStatusLines
	}
	script := scriptForState(st)
	expW := scaleDP(dpi, 336)
	if clientW > 0 {
		maxW := max(scaleDP(dpi, 256), clientW-scaleDP(dpi, 16))
		if expW > maxW {
			expW = maxW
		}
	}
	statusMaxW := max(scaleDP(dpi, 120), expW-scaleDP(dpi, 28))

	saveCache := func(tw int32, cnt int, lines []string) (int32, int, []string) {
		e.measureValid = true
		e.measureState = keySt
		e.measureDPI = dpi
		e.measureClientW = clientW
		e.cachedTitleW = tw
		e.cachedStatusCnt = cnt
		e.cachedStatusLines = lines
		return tw, cnt, lines
	}

	if w, ok := e.dw.measureLineWidth(dpi, script, styleCompact, compactPrimaryText(st)); ok {
		titleW = w
		if cnt, ok := e.dw.measureWrappedLines(dpi, script, styleStatus, st.StatusLine, statusMaxW, 2); ok {
			return saveCache(titleW, cnt, nil)
		}
	}

	dc, _, _ := procGetDC.Call(0)
	if dc == 0 {
		if strings.TrimSpace(st.StatusLine) != "" {
			return saveCache(titleW, 1, []string{st.StatusLine})
		}
		return saveCache(titleW, 0, nil)
	}
	defer procReleaseDC.Call(0, dc)
	fonts := getIslandFonts(dpi, script)
	if titleW <= 0 {
		titleW = measureLineWidthDC(dc, fonts.compactTitle, compactPrimaryText(st))
	}
	statusLines = wrapStatusLines(dc, fonts.status, st.StatusLine, statusMaxW, 2)
	return saveCache(titleW, len(statusLines), statusLines)
}

func (e *entry) syncAndRender(hwnd uintptr, now time.Time, forcePaint bool) {
	e.refreshSystemPrefs(now)

	e.mu.Lock()
	st := e.state
	e.mu.Unlock()

	pid := st.PID
	if pid != e.hookPID {
		e.discovery = ownerDiscovery{}
	}
	e.ensureOwnerHooks(hwnd, pid)

	newlyOwned := false
	if e.owner != 0 {
		valid, _, _ := procIsWindow.Call(e.owner)
		var opid uint32
		if valid != 0 {
			_, _, _ = procGetWindowPID.Call(e.owner, uintptr(unsafe.Pointer(&opid)))
		}
		if valid == 0 || (pid != 0 && opid != pid) {
			e.owner = 0
		}
	}
	if e.owner == 0 && pid != 0 {
		owner := e.discovery.probe(now, pid, findOwnerWindow)
		if owner != 0 {
			e.owner = owner
			newlyOwned = true
			e.setOwnedBy(hwnd, owner)
			e.setOwnedBy(e.tipHwnd, owner)
			e.setOwnedBy(e.shieldHwnd, owner)
		}
	}

	if e.owner == 0 {
		e.hideAll(hwnd)
		e.updateTimerCadence(hwnd, false)
		return
	}
	iconic, _, _ := procIsIconic.Call(e.owner)
	vis, _, _ := procIsWindowVisible.Call(e.owner)
	if iconic == 0 && vis == 0 && pid != 0 {
		// Handle display renderers that hide an initial/splash window and open a
		// replacement top-level display window under the same process ID.
		if alt := e.discovery.probe(now, pid, findOwnerWindow); alt != 0 && alt != e.owner {
			e.owner = alt
			newlyOwned = true
			e.setOwnedBy(hwnd, alt)
			e.setOwnedBy(e.tipHwnd, alt)
			e.setOwnedBy(e.shieldHwnd, alt)
			iconic, _, _ = procIsIconic.Call(e.owner)
			vis, _, _ = procIsWindowVisible.Call(e.owner)
		}
	}
	if iconic != 0 || vis != 0 {
		e.discovery = ownerDiscovery{}
	}
	if iconic != 0 || vis == 0 {
		e.hideAll(hwnd)
		e.updateTimerCadence(hwnd, false)
		return
	}
	var cr winRect
	if ok, _, _ := procGetClientRect.Call(e.owner, uintptr(unsafe.Pointer(&cr))); ok == 0 || cr.Right <= 0 || cr.Bottom <= 0 {
		e.hideAll(hwnd)
		e.setTimerCadence(hwnd, timerIdleMs)
		return
	}
	origin := winPoint{X: 0, Y: 0}
	if ok, _, _ := procClientToScreen.Call(e.owner, uintptr(unsafe.Pointer(&origin))); ok == 0 {
		e.hideAll(hwnd)
		e.setTimerCadence(hwnd, timerIdleMs)
		return
	}

	clientW := cr.Right - cr.Left
	clientH := cr.Bottom - cr.Top
	dpi := queryWindowDPI(e.owner)
	e.clientOrigin = origin
	e.clientW = clientW
	e.clientH = clientH
	e.dpi = dpi

	titleW, statusCnt, statusLines := e.measureTextForState(st, dpi, clientW)
	e.statusLines = statusLines
	layout := computeIslandLayout(st, dpi, clientW, titleW, statusCnt, e.ctrl.morph)
	e.layout = layout

	pillLocalOrigin := e.ctrl.currentPillOrigin(clientW, clientH, layout.PillW, layout.PillH, dpi, now)
	pillScreenX := origin.X + pillLocalOrigin.X
	pillScreenY := origin.Y + pillLocalOrigin.Y
	e.pillScreenX = pillScreenX
	e.pillScreenY = pillScreenY

	winX := pillScreenX - layout.PadX
	winY := pillScreenY - layout.PadTop

	wasHidden := !e.visible
	screenDC, _, _ := procGetDC.Call(0)
	if screenDC == 0 {
		return
	}
	defer procReleaseDC.Call(0, screenDC)

	animatingGeometry := e.ctrl.dragging || e.ctrl.snapping || !e.ctrl.morphStart.IsZero()
	pulse := e.ctrl.pulseIntensity(now)
	breathing := !e.ctrl.reducedMotion && !e.ctrl.isPaused() && !e.ctrl.isCompleted()
	sizeChanged := layout.CanvasW != e.lastCanvasW || layout.CanvasH != e.lastCanvasH
	posChanged := winX != e.lastWinX || winY != e.lastWinY
	needRedraw := forcePaint || wasHidden || sizeChanged || animatingGeometry || pulse > 0.005 || breathing
	if needRedraw {
		fonts := getIslandFonts(dpi, scriptForState(st))
		ok := renderIslandFrame(&e.canvas, &e.scratch, screenDC, renderParams{
			state:       st,
			layout:      layout,
			statusLines: statusLines,
			fonts:       fonts,
			dw:          &e.dw,
			hoverZone:   e.ctrl.hoverZone,
			pressedZone: e.ctrl.pressedZone,
			breath:      e.ctrl.breathLevel(now),
			pulse:       pulse,
			baseCache:   &e.baseCache,
		})
		if ok {
			dstPt := winPoint{X: winX, Y: winY}
			dstSz := winSize{CX: layout.CanvasW, CY: layout.CanvasH}
			srcPt := winPoint{X: 0, Y: 0}
			blend := blendFunction{
				BlendOp:             acSrcOver,
				SourceConstantAlpha: 255,
				AlphaFormat:         acSrcAlpha,
			}
			_, _, _ = procUpdateLayeredWindow.Call(
				hwnd,
				screenDC,
				uintptr(unsafe.Pointer(&dstPt)),
				uintptr(unsafe.Pointer(&dstSz)),
				e.canvas.hdc,
				uintptr(unsafe.Pointer(&srcPt)),
				0,
				uintptr(unsafe.Pointer(&blend)),
				ulwAlpha,
			)
			e.lastWinX = winX
			e.lastWinY = winY
			e.lastCanvasW = layout.CanvasW
			e.lastCanvasH = layout.CanvasH
		}
	} else if posChanged {
		dstPt := winPoint{X: winX, Y: winY}
		_, _, _ = procUpdateLayeredWindow.Call(hwnd, 0, uintptr(unsafe.Pointer(&dstPt)), 0, 0, 0, 0, 0, 0)
		e.lastWinX = winX
		e.lastWinY = winY
	}

	needZOrder := wasHidden || newlyOwned || !e.isStrictlyAbove(hwnd, e.owner) ||
		(e.shieldVisible && e.shieldHwnd != 0 && (!e.isStrictlyAbove(e.shieldHwnd, e.owner) || !e.isStrictlyAbove(hwnd, e.shieldHwnd)))
	if needZOrder {
		insertAfter, ownerTopmost := e.insertAfterAboveOwner(e.owner)
		flags := uintptr(swpNoMove | swpNoSize | swpNoActivate | swpNoOwnerZ)
		if ownerTopmost {
			hudEx, _, _ := procGetWindowLongPtr.Call(hwnd, ^uintptr(19))
			if hudEx&wsExTopmost == 0 && insertAfter != hwndTopmost {
				// Promote into the topmost Z-band first; Win32 ignores a topmost HWND
				// insertAfter when the target window is still non-topmost.
				_, _, _ = procSetWindowPos.Call(hwnd, hwndTopmost, 0, 0, 0, 0, flags)
			}
		} else {
			for _, h := range []uintptr{hwnd, e.shieldHwnd, e.tipHwnd} {
				if h == 0 {
					continue
				}
				hEx, _, _ := procGetWindowLongPtr.Call(h, ^uintptr(19))
				if hEx&wsExTopmost != 0 {
					_, _, _ = procSetWindowPos.Call(h, hwndNoTopmost, 0, 0, 0, 0, flags)
				}
			}
		}
		if wasHidden {
			flags |= swpShowWindow
		}
		_, _, _ = procSetWindowPos.Call(hwnd, insertAfter, 0, 0, 0, 0, flags)
		e.visible = true
	}

	// Sync input shield strictly behind hwnd, above VM owner.
	e.syncShield(hwnd, st.InputLocked, origin, clientW, clientH, needZOrder)

	// Sync compact quick-action button tooltip strictly above hwnd.
	e.syncTooltip(hwnd, screenDC, st, now)
}

func (e *entry) syncShield(hwnd uintptr, inputLocked bool, origin winPoint, clientW, clientH int32, forceZ bool) {
	if e.shieldHwnd == 0 {
		return
	}
	if inputLocked && clientW > 0 && clientH > 0 {
		target := winRect{Left: origin.X, Top: origin.Y, Right: origin.X + clientW, Bottom: origin.Y + clientH}
		if !e.shieldVisible || target != e.shieldRect || forceZ {
			sFlags := uintptr(swpNoActivate | swpNoOwnerZ)
			if !e.shieldVisible {
				sFlags |= swpShowWindow
			}
			_, _, _ = procSetWindowPos.Call(e.shieldHwnd, hwnd, uintptr(origin.X), uintptr(origin.Y), uintptr(clientW), uintptr(clientH), sFlags)
			e.shieldVisible = true
			e.shieldRect = target
		}
	} else if e.shieldVisible {
		_, _, _ = procShowWindow.Call(e.shieldHwnd, swHide)
		e.shieldVisible = false
	}
}

func (e *entry) syncTooltip(hwnd, screenDC uintptr, st State, now time.Time) {
	if e.tipHwnd == 0 {
		return
	}
	var wantZone hitZone
	var tipLabel string
	var btnRect rect2i
	if !e.ctrl.dragging {
		if e.ctrl.morph < 0.25 {
			switch e.ctrl.hoverZone {
			case zoneToggle:
				if e.layout.HasToggle {
					wantZone = zoneToggle
					btnRect = e.layout.CompactToggleBtn
					if st.CanResume {
						tipLabel = st.ResumeLabel
					} else {
						tipLabel = st.PauseLabel
					}
				}
			case zoneStop:
				wantZone = zoneStop
				btnRect = e.layout.CompactStopBtn
				if st.Completed {
					tipLabel = st.CloseLabel
				} else {
					tipLabel = st.StopLabel
				}
			}
		} else if e.ctrl.morph > 0.75 && e.ctrl.hoverZone == zoneFold && e.layout.ExpandedFoldBtn.width() > 0 {
			wantZone = zoneFold
			btnRect = e.layout.ExpandedFoldBtn
			tipLabel = st.CollapseLabel
		}
	}

	if wantZone == zoneNone || tipLabel == "" {
		e.tipTargetZone = zoneNone
		e.tipHoverSince = time.Time{}
		if e.tipVisible {
			_, _, _ = procShowWindow.Call(e.tipHwnd, swHide)
			e.tipVisible = false
			e.tipText = ""
		}
		return
	}

	if e.tipTargetZone != wantZone {
		e.tipTargetZone = wantZone
		e.tipHoverSince = now
		if e.tipVisible {
			_, _, _ = procShowWindow.Call(e.tipHwnd, swHide)
			e.tipVisible = false
		}
		return
	}

	if now.Sub(e.tipHoverSince) < tooltipHoverDur {
		return
	}

	dpi := e.dpi
	script := scriptForState(st)
	fonts := getIslandFonts(dpi, script)
	textW, okW := e.dw.measureLineWidth(dpi, script, styleTip, tipLabel)
	if !okW || textW <= 0 {
		textW = measureLineWidthDC(screenDC, fonts.status, tipLabel)
	}
	padX := scaleDP(dpi, 10)
	tipW := max(scaleDP(dpi, 38), textW+padX*2)
	tipH := scaleDP(dpi, 24)
	shadowPad := scaleDP(dpi, 4)
	canvasW := tipW + shadowPad*2
	canvasH := tipH + shadowPad*2

	if !e.tipCanvas.ensure(screenDC, canvasW, canvasH) {
		return
	}
	e.tipCanvas.clear()
	pillR := rect2i{Left: shadowPad, Top: shadowPad, Right: shadowPad + tipW, Bottom: shadowPad + tipH}
	e.tipCanvas.paintTactilePill(pillR, scaleDPF(dpi, 7), rgba{255, 255, 255}, rgba{248, 249, 252}, 1.0, rgba{15, 23, 42}, 0.12, 0)
	drewTip := false
	if e.dw.beginSurface(&e.tipCanvas) {
		drewTip = e.dw.drawText(dpi, script, styleTip, tipLabel, pillR, dwAlignCenter, 1, rgba{29, 29, 31}, 0.96)
		e.dw.endSurface()
	}
	if !drewTip {
		e.tipCanvas.drawAlphaText(&e.scratch, screenDC, fonts.status, tipLabel, pillR, dtCenter|dtVCenter|dtSingleLine, rgba{29, 29, 31}, 0.96)
	}

	btnCenterX := e.pillScreenX + (btnRect.Left+btnRect.Right)/2
	tipX := btnCenterX - canvasW/2
	gapY := scaleDP(dpi, 6)
	var tipY int32
	switch e.ctrl.anchor {
	case AnchorBottomLeft, AnchorBottomCenter, AnchorBottomRight:
		tipY = e.pillScreenY - gapY - tipH - shadowPad
	default:
		tipY = e.pillScreenY + e.layout.PillH + gapY - shadowPad
	}
	tipX = clampInt32(tipX, e.clientOrigin.X, max(e.clientOrigin.X, e.clientOrigin.X+e.clientW-canvasW))

	dstPt := winPoint{X: tipX, Y: tipY}
	dstSz := winSize{CX: canvasW, CY: canvasH}
	srcPt := winPoint{X: 0, Y: 0}
	blend := blendFunction{BlendOp: acSrcOver, SourceConstantAlpha: 255, AlphaFormat: acSrcAlpha}
	_, _, _ = procUpdateLayeredWindow.Call(
		e.tipHwnd,
		screenDC,
		uintptr(unsafe.Pointer(&dstPt)),
		uintptr(unsafe.Pointer(&dstSz)),
		e.tipCanvas.hdc,
		uintptr(unsafe.Pointer(&srcPt)),
		0,
		uintptr(unsafe.Pointer(&blend)),
		ulwAlpha,
	)
	if !e.tipVisible || e.tipText != tipLabel {
		// Position tooltip cleanly above hwnd (HWND_TOP = 0 within owner group).
		flags := uintptr(swpNoMove | swpNoSize | swpNoActivate | swpNoOwnerZ | swpShowWindow)
		_, _, _ = procSetWindowPos.Call(e.tipHwnd, 0, 0, 0, 0, 0, flags)
		e.tipVisible = true
		e.tipText = tipLabel
	}
}

func (e *entry) hideAll(hwnd uintptr) {
	if e.tipVisible && e.tipHwnd != 0 {
		_, _, _ = procShowWindow.Call(e.tipHwnd, swHide)
		e.tipVisible = false
	}
	if e.shieldVisible && e.shieldHwnd != 0 {
		_, _, _ = procShowWindow.Call(e.shieldHwnd, swHide)
		e.shieldVisible = false
	}
	if e.visible {
		_, _, _ = procShowWindow.Call(hwnd, swHide)
		e.visible = false
	}
}

func (e *entry) updateTimerCadence(hwnd uintptr, highFreq bool) {
	if !e.visible {
		if e.discovery.delay != 0 {
			e.setTimerCadence(hwnd, e.discovery.delay)
		} else {
			e.setTimerCadence(hwnd, timerIdleMs)
		}
		return
	}
	if highFreq || e.ctrl.dragging || !e.tipHoverSince.IsZero() {
		e.setTimerCadence(hwnd, timerFastMs)
		return
	}
	if !e.ctrl.reducedMotion && !e.ctrl.isPaused() && !e.ctrl.isCompleted() {
		e.setTimerCadence(hwnd, timerBreathMs)
		return
	}
	e.setTimerCadence(hwnd, timerIdleMs)
}
