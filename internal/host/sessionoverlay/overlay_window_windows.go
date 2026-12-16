//go:build windows

package sessionoverlay

import (
	"fmt"
	"runtime"
	"syscall"
	"time"
	"unsafe"
)

func ensureOverlayClass() (string, string, string, uintptr) {
	hInst, _, _ := procGetModuleHandleW.Call(0)
	classOnce.Do(func() {
		seq := classSeq.Add(1)
		hArrow, _, _ := procLoadCursorW.Call(0, idcArrow)

		reg := func(name string, proc uintptr) {
			ptr, _ := syscall.UTF16PtrFromString(name)
			wc := wndClassExW{
				LpfnWndProc:   proc,
				HInstance:     hInst,
				HCursor:       hArrow,
				LpszClassName: ptr,
			}
			wc.CbSize = uint32(unsafe.Sizeof(wc))
			_, _, _ = procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
		}

		className = fmt.Sprintf("ReimsGoAgentSessionIsland_%d", seq)
		tipClassName = fmt.Sprintf("ReimsGoAgentSessionTip_%d", seq)
		shieldClassName = fmt.Sprintf("ReimsGoAgentInputShield_%d", seq)

		reg(className, wndProcCB)
		reg(tipClassName, passiveWndCB)
		reg(shieldClassName, shieldWndProcCB)
	})
	return className, tipClassName, shieldClassName, hInst
}

func windowsReducedMotion() bool {
	var anim int32 = 1
	ok, _, _ := procSystemParametersInfoW.Call(spiGetClientAreaAnimation, 0, uintptr(unsafe.Pointer(&anim)), 0)
	return ok != 0 && anim == 0
}

func queryWindowDPI(hwnd uintptr) int32 {
	if hwnd != 0 && procGetDpiForWindow.Find() == nil {
		if d, _, _ := procGetDpiForWindow.Call(hwnd); d >= 96 {
			return int32(d)
		}
	}
	return 96
}

func winEventHookProc(hook, event, hwnd, idObject, idChild, thread, ms uintptr) uintptr {
	winEventMu.Lock()
	fn := winEventHooks[hook]
	winEventMu.Unlock()
	if fn != nil {
		fn(uint32(event), hwnd, int32(idObject), int32(idChild))
	}
	return 0
}

func registerWinEventHook(minEvent, maxEvent, pid uint32, fn func(event uint32, hwnd uintptr, idObject, idChild int32)) func() {
	h, _, _ := procSetWinEventHook.Call(
		uintptr(minEvent),
		uintptr(maxEvent),
		0,
		winEventCB,
		uintptr(pid),
		0,
		0, // WINEVENT_OUTOFCONTEXT
	)
	if h == 0 {
		return func() {}
	}
	winEventMu.Lock()
	winEventHooks[h] = fn
	winEventMu.Unlock()
	return func() {
		_, _, _ = procUnhookWinEvent.Call(h)
		winEventMu.Lock()
		delete(winEventHooks, h)
		winEventMu.Unlock()
	}
}

func (e *entry) run() {
	defer close(e.done)
	defer func() {
		// Remove this entry if its window thread exited early (for example if
		// CreateWindowExW returned 0) so a subsequent Upsert can recreate it.
		if e.mgr == nil {
			return
		}
		e.mu.Lock()
		vmKey := e.state.VMKey
		e.mu.Unlock()
		if vmKey == "" {
			return
		}
		e.mgr.mu.Lock()
		if e.mgr.items[vmKey] == e {
			delete(e.mgr.items, vmKey)
		}
		e.mgr.mu.Unlock()
	}()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	cls, tipCls, shieldCls, hInst := ensureOverlayClass()
	clsPtr, _ := syscall.UTF16PtrFromString(cls)
	titlePtr, _ := syscall.UTF16PtrFromString("Reims-Go Agent Session")

	hwnd, _, _ := procCreateWindowExW.Call(
		wsExLayered|wsExToolWin|wsExNoAct,
		uintptr(unsafe.Pointer(clsPtr)),
		uintptr(unsafe.Pointer(titlePtr)),
		wsPopup|wsClipSibs,
		0, 0, 1, 1,
		0, 0, hInst, 0,
	)
	if hwnd == 0 {
		return
	}

	// Mini matte-obsidian tooltip window for compact quick-action buttons.
	tClsPtr, _ := syscall.UTF16PtrFromString(tipCls)
	tTitlePtr, _ := syscall.UTF16PtrFromString("Reims-Go Session Tip")
	tipHwnd, _, _ := procCreateWindowExW.Call(
		wsExLayered|wsExTransparent|wsExToolWin|wsExNoAct,
		uintptr(unsafe.Pointer(tClsPtr)),
		uintptr(unsafe.Pointer(tTitlePtr)),
		wsPopup|wsClipSibs,
		0, 0, 1, 1,
		0, 0, hInst, 0,
	)

	// Transparent client-area mouse shield (1/255 alpha: visually invisible,
	// hit-testable by DWM so QEMU receives zero mouse move/click/wheel while
	// the Windows host cursor stays free to move and click the HUD above it).
	sClsPtr, _ := syscall.UTF16PtrFromString(shieldCls)
	sTitlePtr, _ := syscall.UTF16PtrFromString("Reims-Go Input Shield")
	shieldHwnd, _, _ := procCreateWindowExW.Call(
		wsExLayered|wsExToolWin|wsExNoAct,
		uintptr(unsafe.Pointer(sClsPtr)),
		uintptr(unsafe.Pointer(sTitlePtr)),
		wsPopup|wsClipSibs,
		0, 0, 1, 1,
		0, 0, hInst, 0,
	)
	if shieldHwnd != 0 {
		_, _, _ = procSetLayeredAttr.Call(shieldHwnd, 0, 1, lwaAlpha)
	}

	now := time.Now()
	e.hwndSelf = hwnd
	e.tipHwnd = tipHwnd
	e.shieldHwnd = shieldHwnd
	e.dpi = 96
	e.ctrl = newIslandController(now, windowsReducedMotion())
	e.lastPrefCheck = now
	e.unhookFG = registerWinEventHook(eventSystemForeground, eventSystemForeground, 0,
		func(event uint32, targetHwnd uintptr, idObject, idChild int32) {
			if targetHwnd != 0 && !e.isOverlayWindow(targetHwnd) {
				if e.ownerEvtPost.CompareAndSwap(false, true) {
					_, _, _ = procPostMessageW.Call(hwnd, wmOwnerEvent, 0, 0)
				}
			}
		})

	hwndMapMu.Lock()
	hwndToEnt[hwnd] = e
	if shieldHwnd != 0 {
		shieldToEnt[shieldHwnd] = e
	}
	hwndMapMu.Unlock()
	defer func() {
		if e.unhookFG != nil {
			e.unhookFG()
			e.unhookFG = nil
		}
		if e.unhookEvents != nil {
			e.unhookEvents()
			e.unhookEvents = nil
		}
		e.dw.release()
		e.baseCache.release()
		e.canvas.release()
		e.scratch.release()
		e.tipCanvas.release()
		hwndMapMu.Lock()
		delete(hwndToEnt, hwnd)
		if shieldHwnd != 0 {
			delete(shieldToEnt, shieldHwnd)
		}
		hwndMapMu.Unlock()
	}()

	e.mu.Lock()
	e.hwnd = hwnd
	initState := e.state
	alreadyClosed := e.closed
	e.mu.Unlock()
	if alreadyClosed {
		e.destroyAuxWindows()
		_, _, _ = procDestroyWindow.Call(hwnd)
		// Drain WM_QUIT posted synchronously by overlayWndProc(WM_DESTROY) so
		// UnlockOSThread never returns a poisoned OS thread to Go's M pool.
		var qmsg winMsg
		_, _, _ = procPeekMessageW.Call(uintptr(unsafe.Pointer(&qmsg)), 0, wmQuit, wmQuit, pmRemove)
		return
	}

	e.ctrl.onStateUpdate(initState, now)
	e.setTimerCadence(hwnd, timerFastMs)
	e.syncAndRender(hwnd, now, true)

	var msg winMsg
	for {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
	}
}

func (e *entry) destroyAuxWindows() {
	if e.unhookFG != nil {
		e.unhookFG()
		e.unhookFG = nil
	}
	if e.unhookEvents != nil {
		e.unhookEvents()
		e.unhookEvents = nil
	}
	if e.tipHwnd != 0 {
		e.setOwnedBy(e.tipHwnd, 0)
		_, _, _ = procDestroyWindow.Call(e.tipHwnd)
		e.tipHwnd = 0
	}
	if e.shieldHwnd != 0 {
		e.setOwnedBy(e.shieldHwnd, 0)
		_, _, _ = procDestroyWindow.Call(e.shieldHwnd)
		e.shieldHwnd = 0
	}
}

func (e *entry) setTimerCadence(hwnd uintptr, ms uint32) {
	if ms == e.timerMs || hwnd == 0 {
		return
	}
	e.timerMs = ms
	_, _, _ = procSetTimer.Call(hwnd, timerSyncID, uintptr(ms), 0)
}

func (e *entry) ensureOwnerHooks(hwnd uintptr, pid uint32) {
	if pid == e.hookPID {
		return
	}
	if e.unhookEvents != nil {
		e.unhookEvents()
		e.unhookEvents = nil
	}
	e.hookPID = pid
	if pid == 0 {
		return
	}
	postOwnerEvt := func() {
		if e.ownerEvtPost.CompareAndSwap(false, true) {
			_, _, _ = procPostMessageW.Call(hwnd, wmOwnerEvent, 0, 0)
		}
	}
	h1 := registerWinEventHook(eventObjectLocation, eventObjectLocation, pid,
		func(event uint32, targetHwnd uintptr, idObject, idChild int32) {
			if idObject == 0 && idChild == 0 && targetHwnd != 0 && targetHwnd == e.owner {
				postOwnerEvt()
			}
		})
	h2 := registerWinEventHook(eventSystemMoveSizeEnd, eventSystemMinimizeEnd, pid,
		func(event uint32, targetHwnd uintptr, idObject, idChild int32) {
			if targetHwnd == e.owner || event == eventSystemMinimizeEnd {
				postOwnerEvt()
			}
		})
	h3 := registerWinEventHook(eventObjectShow, eventObjectShow, pid,
		func(event uint32, targetHwnd uintptr, idObject, idChild int32) {
			if idObject == 0 && idChild == 0 && targetHwnd != 0 && !e.isOverlayWindow(targetHwnd) && (e.owner == 0 || targetHwnd == e.owner) {
				postOwnerEvt()
			}
		})
	e.unhookEvents = func() {
		h3()
		h2()
		h1()
	}
}

func rgb(r, g, b uint8) uintptr {
	return uintptr(uint32(r) | uint32(g)<<8 | uint32(b)<<16)
}

func drawWinText(hdc uintptr, text string, r *winRect, flags uintptr) {
	if text == "" {
		return
	}
	u16, err := syscall.UTF16FromString(text)
	if err != nil || len(u16) == 0 {
		return
	}
	_, _, _ = procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(&u16[0])), uintptr(len(u16)-1), uintptr(unsafe.Pointer(r)), flags)
}

func passiveWndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	switch msg {
	case wmMouseAct:
		return maNoActivate
	case wmEraseBkgnd:
		return 1
	case wmPaint:
		var ps paintStruct
		if hdc, _, _ := procBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps))); hdc != 0 {
			_, _, _ = procEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
		}
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return r
}

func shieldWndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	switch msg {
	case wmMouseAct:
		return maNoActivate
	case wmSetCursor:
		hArrow, _, _ := procLoadCursorW.Call(0, idcArrow)
		if hArrow != 0 {
			_, _, _ = procSetCursor.Call(hArrow)
		}
		return 1
	case wmLButtonDown, wmRButtonDown:
		// Notify the Dynamic Island so it expands with a soft rim pulse to show
		// why VM clicks are blocked and surface the Pause/Takeover button.
		hwndMapMu.RLock()
		e := shieldToEnt[hwnd]
		hwndMapMu.RUnlock()
		if e != nil {
			e.mu.Lock()
			target := e.hwnd
			e.mu.Unlock()
			if target != 0 {
				_, _, _ = procPostMessageW.Call(target, wmLockedClick, 0, 0)
			}
		}
		return 0
	case wmMouseMove, wmLButtonUp, wmRButtonUp,
		wmMButtonDown, wmMButtonUp, wmXButtonDown, wmXButtonUp,
		wmMouseWheel, wmMouseHWheel:
		return 0
	case wmPaint:
		var ps paintStruct
		if hdc, _, _ := procBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps))); hdc != 0 {
			_, _, _ = procEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
		}
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return r
}

func cursorScreenPos() point2i {
	var pt winPoint
	_, _, _ = procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	return point2i{X: pt.X, Y: pt.Y}
}

func lParamPoint(lParam uintptr) point2i {
	return point2i{
		X: int32(int16(lParam & 0xFFFF)),
		Y: int32(int16((lParam >> 16) & 0xFFFF)),
	}
}

func overlayWndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	hwndMapMu.RLock()
	e := hwndToEnt[hwnd]
	hwndMapMu.RUnlock()

	switch msg {
	case wmMouseAct:
		return maNoActivate
	case wmEraseBkgnd:
		return 1
	case wmPaint:
		var ps paintStruct
		if hdc, _, _ := procBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps))); hdc != 0 {
			_, _, _ = procEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
		}
		return 0
	case wmSetCursor:
		if e != nil && (e.ctrl.hoverZone == zoneToggle || e.ctrl.hoverZone == zoneStop || e.ctrl.hoverZone == zoneFold) {
			hHand, _, _ := procLoadCursorW.Call(0, idcHand)
			if hHand != 0 {
				_, _, _ = procSetCursor.Call(hHand)
				return 1
			}
		}
		hArrow, _, _ := procLoadCursorW.Call(0, idcArrow)
		if hArrow != 0 {
			_, _, _ = procSetCursor.Call(hArrow)
			return 1
		}
	case wmSyncState:
		if e != nil {
			now := time.Now()
			e.mu.Lock()
			st := e.state
			e.mu.Unlock()
			e.ctrl.onStateUpdate(st, now)
			e.syncAndRender(hwnd, now, true)
			e.updateTimerCadence(hwnd, true)
		}
		return 0
	case wmLockedClick:
		if e != nil {
			now := time.Now()
			e.ctrl.onLockedScreenClick(now)
			e.syncAndRender(hwnd, now, true)
			e.updateTimerCadence(hwnd, true)
		}
		return 0
	case wmOwnerEvent:
		if e != nil {
			e.ownerEvtPost.Store(false)
			now := time.Now()
			e.syncAndRender(hwnd, now, true)
		}
		return 0
	case wmDPIChanged:
		if e != nil {
			now := time.Now()
			e.syncAndRender(hwnd, now, true)
		}
		return 0
	case wmTimer:
		if e != nil {
			now := time.Now()
			_, highFreq := e.ctrl.tick(now)
			e.syncAndRender(hwnd, now, highFreq)
			e.updateTimerCadence(hwnd, highFreq)
		}
		return 0
	case wmMouseMove:
		if e != nil {
			if !e.trackingMouse {
				tme := trackMouseStruct{
					CbSize:    uint32(unsafe.Sizeof(trackMouseStruct{})),
					DwFlags:   tmeLeave,
					HwndTrack: hwnd,
				}
				_, _, _ = procTrackMouseEvent.Call(uintptr(unsafe.Pointer(&tme)))
				e.trackingMouse = true
			}
			now := time.Now()
			clientPt := lParamPoint(lParam)
			pillLocal := point2i{X: clientPt.X - e.layout.PadX, Y: clientPt.Y - e.layout.PadTop}
			hoverChanged, moved := e.ctrl.onPointerMove(cursorScreenPos(), pillLocal, e.clientW, e.clientH, e.layout, now)
			if hoverChanged || moved {
				e.syncAndRender(hwnd, now, true)
			}
			e.updateTimerCadence(hwnd, e.ctrl.dragging)
		}
		return 0
	case wmMouseLeave:
		if e != nil {
			e.trackingMouse = false
			now := time.Now()
			if e.ctrl.onPointerLeave(now) {
				e.syncAndRender(hwnd, now, true)
			}
			e.updateTimerCadence(hwnd, false)
		}
		return 0
	case wmLButtonDown:
		if e != nil {
			now := time.Now()
			clientPt := lParamPoint(lParam)
			pillLocal := point2i{X: clientPt.X - e.layout.PadX, Y: clientPt.Y - e.layout.PadTop}
			curOrigin := point2i{X: e.pillScreenX - e.clientOrigin.X, Y: e.pillScreenY - e.clientOrigin.Y}
			e.ctrl.onPointerDown(cursorScreenPos(), pillLocal, curOrigin, e.layout, now)
			if e.ctrl.pressedZone != zoneNone {
				_, _, _ = procSetCapture.Call(hwnd)
				e.syncAndRender(hwnd, now, true)
				e.updateTimerCadence(hwnd, true)
			}
		}
		return 0
	case wmLButtonUp:
		if e != nil {
			now := time.Now()
			clientPt := lParamPoint(lParam)
			pillLocal := point2i{X: clientPt.X - e.layout.PadX, Y: clientPt.Y - e.layout.PadTop}
			act, snapped := e.ctrl.onPointerUp(pillLocal, e.clientW, e.clientH, e.layout, now)
			// Release mouse capture AFTER consuming pressedZone/dragging because
			// ReleaseCapture synchronously dispatches WM_CAPTURECHANGED.
			_, _, _ = procReleaseCapture.Call()
			e.syncAndRender(hwnd, now, true)
			e.updateTimerCadence(hwnd, snapped || !e.ctrl.morphStart.IsZero())

			if act != actionNone {
				e.mu.Lock()
				st := e.state
				e.mu.Unlock()
				switch act {
				case actionStop:
					if st.Completed {
						if e.mgr.cb.OnDismiss != nil {
							go e.mgr.cb.OnDismiss(st.VMKey)
						} else if e.mgr.cb.OnStop != nil {
							go e.mgr.cb.OnStop(st.VMKey)
						}
					} else if e.mgr.cb.OnStop != nil {
						go e.mgr.cb.OnStop(st.VMKey)
					}
				case actionToggle:
					if st.CanResume && e.mgr.cb.OnResume != nil {
						go e.mgr.cb.OnResume(st.VMKey)
					} else if !st.CanResume && st.CanPause && e.mgr.cb.OnPause != nil {
						go e.mgr.cb.OnPause(st.VMKey)
					}
				}
			}
		}
		return 0
	case wmCaptureChanged:
		if e != nil && (e.ctrl.dragging || e.ctrl.pressedZone != zoneNone) {
			now := time.Now()
			if e.ctrl.dragging {
				_, _ = e.ctrl.onPointerUp(point2i{-1, -1}, e.clientW, e.clientH, e.layout, now)
			} else {
				e.ctrl.pressedZone = zoneNone
				e.ctrl.dragCandidate = false
			}
			e.syncAndRender(hwnd, now, true)
		}
		return 0
	case wmClose:
		if e != nil {
			e.destroyAuxWindows()
			e.setOwnedBy(hwnd, 0)
		}
		_, _, _ = procKillTimer.Call(hwnd, timerSyncID)
		_, _, _ = procDestroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		_, _, _ = procPostQuitMessage.Call(0)
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return r
}
