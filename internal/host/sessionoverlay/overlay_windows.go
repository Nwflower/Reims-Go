//go:build windows

package sessionoverlay

import (
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"
)

const (
	wmDestroy     = 0x0002
	wmPaint       = 0x000F
	wmClose       = 0x0010
	wmSetCursor   = 0x0020
	wmMouseAct    = 0x0021
	wmTimer       = 0x0113
	wmMouseMove   = 0x0200
	wmLButtonDown = 0x0201
	wmLButtonUp   = 0x0202
	wmRButtonDown = 0x0204
	wmRButtonUp   = 0x0205
	wmMButtonDown = 0x0207
	wmMButtonUp   = 0x0208
	wmMouseWheel  = 0x020A
	wmXButtonDown = 0x020B
	wmXButtonUp   = 0x020C
	wmMouseHWheel = 0x020E
	wmSyncState   = 0x8003
	maNoActivate  = 3
	idcArrow      = 32512
	wsPopup       = 0x80000000
	wsClipSibs    = 0x04000000
	wsExLayered   = 0x00080000
	wsExToolWin   = 0x00000080
	wsExNoAct     = 0x08000000
	lwaAlpha      = 0x00000002
	swpNoSize     = 0x0001
	swpNoZOrder   = 0x0004
	swpNoActivate = 0x0010
	swpShowWindow = 0x0040
	swpNoOwnerZ   = 0x0200
	swHide        = 0
	dtLeft        = 0x00000000
	dtCenter      = 0x00000001
	dtVCenter     = 0x00000004
	dtSingleLine  = 0x00000020
	dtEndEllipsis = 0x00008000
	transparent   = 1
	gwlpOwner     = -8
	timerSyncID   = 1
	hudWidth      = 460
	hudHeight     = 58
)

var (
	user32               = syscall.NewLazyDLL("user32.dll")
	gdi32                = syscall.NewLazyDLL("gdi32.dll")
	kernel32             = syscall.NewLazyDLL("kernel32.dll")
	procRegisterClassExW = user32.NewProc("RegisterClassExW")
	procCreateWindowExW  = user32.NewProc("CreateWindowExW")
	procDestroyWindow    = user32.NewProc("DestroyWindow")
	procDefWindowProcW   = user32.NewProc("DefWindowProcW")
	procGetMessageW      = user32.NewProc("GetMessageW")
	procTranslateMessage = user32.NewProc("TranslateMessage")
	procDispatchMessageW = user32.NewProc("DispatchMessageW")
	procPostMessageW     = user32.NewProc("PostMessageW")
	procPostQuitMessage  = user32.NewProc("PostQuitMessage")
	procInvalidateRect   = user32.NewProc("InvalidateRect")
	procBeginPaint       = user32.NewProc("BeginPaint")
	procEndPaint         = user32.NewProc("EndPaint")
	procFillRect         = user32.NewProc("FillRect")
	procDrawTextW        = user32.NewProc("DrawTextW")
	procSetTimer         = user32.NewProc("SetTimer")
	procKillTimer        = user32.NewProc("KillTimer")
	procShowWindow       = user32.NewProc("ShowWindow")
	procSetWindowPos     = user32.NewProc("SetWindowPos")
	procSetLayeredAttr   = user32.NewProc("SetLayeredWindowAttributes")
	procIsWindow         = user32.NewProc("IsWindow")
	procIsWindowVisible  = user32.NewProc("IsWindowVisible")
	procIsIconic         = user32.NewProc("IsIconic")
	procGetClientRect    = user32.NewProc("GetClientRect")
	procClientToScreen   = user32.NewProc("ClientToScreen")
	procEnumWindows      = user32.NewProc("EnumWindows")
	procGetWindowPID     = user32.NewProc("GetWindowThreadProcessId")
	procGetWindowLongPtr = user32.NewProc("GetWindowLongPtrW")
	procSetWindowLongPtr = user32.NewProc("SetWindowLongPtrW")
	procLoadCursorW      = user32.NewProc("LoadCursorW")
	procSetCursor        = user32.NewProc("SetCursor")
	procGetModuleHandleW = kernel32.NewProc("GetModuleHandleW")
	procCreateSolidBrush = gdi32.NewProc("CreateSolidBrush")
	procCreateFontW      = gdi32.NewProc("CreateFontW")
	procSelectObject     = gdi32.NewProc("SelectObject")
	procDeleteObject     = gdi32.NewProc("DeleteObject")
	procSetBkMode        = gdi32.NewProc("SetBkMode")
	procSetTextColor     = gdi32.NewProc("SetTextColor")

	classOnce       sync.Once
	className       string
	shieldClassName string
	classSeq        atomic.Uint64
	hwndMapMu       sync.RWMutex
	hwndToEnt       = map[uintptr]*entry{}
	wndProcCB       = syscall.NewCallback(overlayWndProc)
	shieldWndProcCB = syscall.NewCallback(shieldWndProc)
	enumFindCB      = syscall.NewCallback(enumFindOwnerProc)
)

type winPoint struct{ X, Y int32 }
type winRect struct{ Left, Top, Right, Bottom int32 }

type wndClassExW struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     uintptr
	HIcon         uintptr
	HCursor       uintptr
	HbrBackground uintptr
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       uintptr
}

type paintStruct struct {
	HDC         uintptr
	FErase      int32
	RcPaint     winRect
	FRestore    int32
	FIncUpdate  int32
	RgbReserved [32]byte
}

type winMsg struct {
	HWnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      winPoint
	Private uint32
}

type entry struct {
	mgr *Manager

	mu            sync.Mutex
	state         State
	hwnd          uintptr
	shieldHwnd    uintptr
	owner         uintptr
	visible       bool
	shieldVisible bool
	shieldRect    winRect
	lastX         int32
	lastY         int32
	stopRect      winRect
	pauseRect     winRect
	resRect       winRect
	closed        bool
	done          chan struct{}
}

func (m *Manager) upsertPlatform(state State) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	e, ok := m.items[state.VMKey]
	if ok {
		e.mu.Lock()
		e.state = state
		hwnd := e.hwnd
		e.mu.Unlock()
		m.mu.Unlock()
		if hwnd != 0 {
			_, _, _ = procPostMessageW.Call(hwnd, wmSyncState, 0, 0)
		}
		return
	}
	e = &entry{mgr: m, state: state, done: make(chan struct{})}
	m.items[state.VMKey] = e
	m.mu.Unlock()
	go e.run()
}

func (m *Manager) removePlatform(vmKey string) {
	m.mu.Lock()
	e, ok := m.items[vmKey]
	delete(m.items, vmKey)
	m.mu.Unlock()
	if ok {
		e.close()
	}
}

func (m *Manager) closePlatform() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	list := make([]*entry, 0, len(m.items))
	for _, e := range m.items {
		list = append(list, e)
	}
	m.items = map[string]*entry{}
	m.mu.Unlock()
	for _, e := range list {
		e.close()
	}
}

func (e *entry) close() {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return
	}
	e.closed = true
	hwnd := e.hwnd
	e.mu.Unlock()
	if hwnd != 0 {
		_, _, _ = procPostMessageW.Call(hwnd, wmClose, 0, 0)
	}
	<-e.done
}

func ensureOverlayClass() (string, string, uintptr) {
	hInst, _, _ := procGetModuleHandleW.Call(0)
	classOnce.Do(func() {
		seq := classSeq.Add(1)
		hArrow, _, _ := procLoadCursorW.Call(0, idcArrow)

		className = fmt.Sprintf("ReimsGoAgentSessionOverlay_%d", seq)
		clsPtr, _ := syscall.UTF16PtrFromString(className)
		wc := wndClassExW{
			LpfnWndProc:   wndProcCB,
			HInstance:     hInst,
			HCursor:       hArrow,
			LpszClassName: clsPtr,
		}
		wc.CbSize = uint32(unsafe.Sizeof(wc))
		_, _, _ = procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

		shieldClassName = fmt.Sprintf("ReimsGoAgentInputShield_%d", seq)
		sClsPtr, _ := syscall.UTF16PtrFromString(shieldClassName)
		swc := wndClassExW{
			LpfnWndProc:   shieldWndProcCB,
			HInstance:     hInst,
			HCursor:       hArrow,
			LpszClassName: sClsPtr,
		}
		swc.CbSize = uint32(unsafe.Sizeof(swc))
		_, _, _ = procRegisterClassExW.Call(uintptr(unsafe.Pointer(&swc)))
	})
	return className, shieldClassName, hInst
}

func (e *entry) run() {
	defer close(e.done)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	cls, shieldCls, hInst := ensureOverlayClass()
	clsPtr, _ := syscall.UTF16PtrFromString(cls)
	titlePtr, _ := syscall.UTF16PtrFromString("Reims-Go Agent Session")

	hwnd, _, _ := procCreateWindowExW.Call(
		wsExLayered|wsExToolWin|wsExNoAct,
		uintptr(unsafe.Pointer(clsPtr)),
		uintptr(unsafe.Pointer(titlePtr)),
		wsPopup|wsClipSibs,
		0, 0, hudWidth, hudHeight,
		0, 0, hInst, 0,
	)
	if hwnd == 0 {
		return
	}
	_, _, _ = procSetLayeredAttr.Call(hwnd, 0, 240, lwaAlpha)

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

	hwndMapMu.Lock()
	hwndToEnt[hwnd] = e
	hwndMapMu.Unlock()
	defer func() {
		hwndMapMu.Lock()
		delete(hwndToEnt, hwnd)
		hwndMapMu.Unlock()
	}()

	e.mu.Lock()
	e.hwnd = hwnd
	e.shieldHwnd = shieldHwnd
	alreadyClosed := e.closed
	e.mu.Unlock()
	if alreadyClosed {
		if shieldHwnd != 0 {
			_, _, _ = procDestroyWindow.Call(shieldHwnd)
		}
		_, _, _ = procDestroyWindow.Call(hwnd)
		return
	}

	_, _, _ = procSetTimer.Call(hwnd, timerSyncID, 100, 0)
	e.syncPosition(hwnd)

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

var (
	enumFindMu   sync.Mutex
	enumFindPID  uint32
	enumFindHWND uintptr
)

func enumFindOwnerProc(hwnd, _ uintptr) uintptr {
	var pid uint32
	_, _, _ = procGetWindowPID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if pid != enumFindPID {
		return 1
	}
	vis, _, _ := procIsWindowVisible.Call(hwnd)
	if vis == 0 {
		return 1
	}
	// Skip owned tool/popup windows.
	owner, _, _ := procGetWindowLongPtr.Call(hwnd, ^uintptr(7)) // GWLP_HWNDPARENT = -8
	if owner != 0 {
		return 1
	}
	enumFindHWND = hwnd
	return 0
}

func findOwnerWindow(pid uint32) uintptr {
	if pid == 0 {
		return 0
	}
	enumFindMu.Lock()
	defer enumFindMu.Unlock()
	enumFindPID = pid
	enumFindHWND = 0
	_, _, _ = procEnumWindows.Call(enumFindCB, 0)
	return enumFindHWND
}

func (e *entry) syncPosition(hwnd uintptr) {
	e.mu.Lock()
	pid := e.state.PID
	owner := e.owner
	inputLocked := e.state.InputLocked
	shieldHwnd := e.shieldHwnd
	e.mu.Unlock()

	if owner != 0 {
		valid, _, _ := procIsWindow.Call(owner)
		var opid uint32
		if valid != 0 {
			_, _, _ = procGetWindowPID.Call(owner, uintptr(unsafe.Pointer(&opid)))
		}
		if valid == 0 || (pid != 0 && opid != pid) {
			owner = 0
		}
	}
	if owner == 0 && pid != 0 {
		owner = findOwnerWindow(pid)
		if owner != 0 {
			_, _, _ = procSetWindowLongPtr.Call(hwnd, ^uintptr(7), owner)
			if shieldHwnd != 0 {
				_, _, _ = procSetWindowLongPtr.Call(shieldHwnd, ^uintptr(7), owner)
			}
		}
	}
	e.mu.Lock()
	e.owner = owner
	e.mu.Unlock()

	if owner == 0 {
		e.hide(hwnd)
		return
	}
	iconic, _, _ := procIsIconic.Call(owner)
	vis, _, _ := procIsWindowVisible.Call(owner)
	if iconic != 0 || vis == 0 {
		e.hide(hwnd)
		return
	}
	var cr winRect
	if ok, _, _ := procGetClientRect.Call(owner, uintptr(unsafe.Pointer(&cr))); ok == 0 || cr.Right <= 0 || cr.Bottom <= 0 {
		e.hide(hwnd)
		return
	}
	origin := winPoint{X: 0, Y: 0}
	if ok, _, _ := procClientToScreen.Call(owner, uintptr(unsafe.Pointer(&origin))); ok == 0 {
		e.hide(hwnd)
		return
	}
	clientW := cr.Right - cr.Left
	clientH := cr.Bottom - cr.Top
	x := origin.X + max(int32(8), clientW-hudWidth-16)
	y := origin.Y + 36
	e.mu.Lock()
	moved := !e.visible || x != e.lastX || y != e.lastY
	e.lastX, e.lastY = x, y
	wasHidden := !e.visible
	e.visible = true
	wasShieldVis := e.shieldVisible
	prevShieldRect := e.shieldRect
	e.mu.Unlock()
	if moved {
		flags := uintptr(swpNoSize | swpNoZOrder | swpNoActivate | swpNoOwnerZ)
		if wasHidden {
			flags |= swpShowWindow
		}
		_, _, _ = procSetWindowPos.Call(hwnd, 0, uintptr(x), uintptr(y), 0, 0, flags)
	}
	if shieldHwnd != 0 {
		if inputLocked && clientW > 0 && clientH > 0 {
			target := winRect{Left: origin.X, Top: origin.Y, Right: origin.X + clientW, Bottom: origin.Y + clientH}
			if !wasShieldVis || target != prevShieldRect || moved || wasHidden {
				sFlags := uintptr(swpNoActivate | swpNoOwnerZ)
				if !wasShieldVis {
					sFlags |= swpShowWindow
				}
				// Insert shield strictly behind the HUD hwnd (and above the owned VM window).
				_, _, _ = procSetWindowPos.Call(shieldHwnd, hwnd, uintptr(origin.X), uintptr(origin.Y), uintptr(clientW), uintptr(clientH), sFlags)
				e.mu.Lock()
				e.shieldVisible = true
				e.shieldRect = target
				e.mu.Unlock()
			}
		} else if wasShieldVis {
			_, _, _ = procShowWindow.Call(shieldHwnd, swHide)
			e.mu.Lock()
			e.shieldVisible = false
			e.mu.Unlock()
		}
	}
}

func (e *entry) hide(hwnd uintptr) {
	e.mu.Lock()
	wasVisible := e.visible
	e.visible = false
	wasShieldVis := e.shieldVisible
	e.shieldVisible = false
	shieldHwnd := e.shieldHwnd
	e.mu.Unlock()
	if wasShieldVis && shieldHwnd != 0 {
		_, _, _ = procShowWindow.Call(shieldHwnd, swHide)
	}
	if wasVisible {
		_, _, _ = procShowWindow.Call(hwnd, swHide)
	}
}

func rgb(r, g, b uint8) uintptr {
	return uintptr(uint32(r) | uint32(g)<<8 | uint32(b)<<16)
}

func (e *entry) paint(hwnd uintptr) {
	var ps paintStruct
	hdc, _, _ := procBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
	if hdc == 0 {
		return
	}
	defer procEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))

	e.mu.Lock()
	st := e.state
	e.mu.Unlock()

	var rc winRect
	_, _, _ = procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)))

	bgColor := rgb(28, 30, 36)
	borderColor := rgb(70, 76, 90)
	textColor := rgb(242, 245, 250)
	subColor := rgb(176, 184, 198)
	stopBg := rgb(210, 58, 52)
	pauseBg := rgb(208, 130, 18)
	resBg := rgb(36, 118, 226)
	if !st.Dark {
		bgColor = rgb(248, 249, 252)
		borderColor = rgb(208, 214, 226)
		textColor = rgb(24, 28, 36)
		subColor = rgb(88, 96, 112)
	}

	brBorder, _, _ := procCreateSolidBrush.Call(borderColor)
	_, _, _ = procFillRect.Call(hdc, uintptr(unsafe.Pointer(&rc)), brBorder)
	_, _, _ = procDeleteObject.Call(brBorder)

	inner := winRect{Left: rc.Left + 1, Top: rc.Top + 1, Right: rc.Right - 1, Bottom: rc.Bottom - 1}
	brBg, _, _ := procCreateSolidBrush.Call(bgColor)
	_, _, _ = procFillRect.Call(hdc, uintptr(unsafe.Pointer(&inner)), brBg)
	_, _, _ = procDeleteObject.Call(brBg)

	// Accent dot on the left.
	dot := winRect{Left: 12, Top: 16, Right: 20, Bottom: 24}
	dotColor := rgb(48, 209, 88)
	if st.CanResume {
		dotColor = rgb(255, 159, 10)
	}
	brDot, _, _ := procCreateSolidBrush.Call(dotColor)
	_, _, _ = procFillRect.Call(hdc, uintptr(unsafe.Pointer(&dot)), brDot)
	_, _, _ = procDeleteObject.Call(brDot)

	stopRect := winRect{Left: rc.Right - 64, Top: 14, Right: rc.Right - 10, Bottom: 42}
	var resRect winRect
	var pauseRect winRect
	textRight := stopRect.Left - 8
	if st.CanResume {
		resRect = winRect{Left: stopRect.Left - 62, Top: 14, Right: stopRect.Left - 8, Bottom: 42}
		textRight = resRect.Left - 8
	} else if st.CanPause {
		pauseRect = winRect{Left: stopRect.Left - 62, Top: 14, Right: stopRect.Left - 8, Bottom: 42}
		textRight = pauseRect.Left - 8
	}
	e.mu.Lock()
	e.stopRect = stopRect
	e.pauseRect = pauseRect
	e.resRect = resRect
	e.mu.Unlock()

	fontName, _ := syscall.UTF16PtrFromString("Segoe UI")
	hFontBold, _, _ := procCreateFontW.Call(uintptr(^uint32(13)+1), 0, 0, 0, 600, 0, 0, 0, 1, 0, 0, 5, 0, uintptr(unsafe.Pointer(fontName)))
	hFontReg, _, _ := procCreateFontW.Call(uintptr(^uint32(12)+1), 0, 0, 0, 400, 0, 0, 0, 1, 0, 0, 5, 0, uintptr(unsafe.Pointer(fontName)))
	defer func() {
		if hFontBold != 0 {
			_, _, _ = procDeleteObject.Call(hFontBold)
		}
		if hFontReg != 0 {
			_, _, _ = procDeleteObject.Call(hFontReg)
		}
	}()

	_, _, _ = procSetBkMode.Call(hdc, transparent)

	oldFont, _, _ := procSelectObject.Call(hdc, hFontBold)
	_, _, _ = procSetTextColor.Call(hdc, textColor)
	titleRect := winRect{Left: 28, Top: 8, Right: textRight, Bottom: 28}
	drawWinText(hdc, st.Title, &titleRect, dtLeft|dtVCenter|dtSingleLine|dtEndEllipsis)

	_, _, _ = procSelectObject.Call(hdc, hFontReg)
	_, _, _ = procSetTextColor.Call(hdc, subColor)
	subRect := winRect{Left: 28, Top: 28, Right: textRight, Bottom: 48}
	drawWinText(hdc, st.StatusLine, &subRect, dtLeft|dtVCenter|dtSingleLine|dtEndEllipsis)

	// Draw Stop button.
	brStop, _, _ := procCreateSolidBrush.Call(stopBg)
	_, _, _ = procFillRect.Call(hdc, uintptr(unsafe.Pointer(&stopRect)), brStop)
	_, _, _ = procDeleteObject.Call(brStop)
	_, _, _ = procSelectObject.Call(hdc, hFontBold)
	_, _, _ = procSetTextColor.Call(hdc, rgb(255, 255, 255))
	drawWinText(hdc, st.StopLabel, &stopRect, dtCenter|dtVCenter|dtSingleLine)

	// Draw Resume button when paused, or Pause button while running.
	if st.CanResume {
		brRes, _, _ := procCreateSolidBrush.Call(resBg)
		_, _, _ = procFillRect.Call(hdc, uintptr(unsafe.Pointer(&resRect)), brRes)
		_, _, _ = procDeleteObject.Call(brRes)
		drawWinText(hdc, st.ResumeLabel, &resRect, dtCenter|dtVCenter|dtSingleLine)
	} else if st.CanPause {
		brPause, _, _ := procCreateSolidBrush.Call(pauseBg)
		_, _, _ = procFillRect.Call(hdc, uintptr(unsafe.Pointer(&pauseRect)), brPause)
		_, _, _ = procDeleteObject.Call(brPause)
		drawWinText(hdc, st.PauseLabel, &pauseRect, dtCenter|dtVCenter|dtSingleLine)
	}
	_, _, _ = procSelectObject.Call(hdc, oldFont)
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

func ptInRect(x, y int32, r winRect) bool {
	return r.Right > r.Left && x >= r.Left && x < r.Right && y >= r.Top && y < r.Bottom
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
	case wmMouseMove, wmLButtonDown, wmLButtonUp, wmRButtonDown, wmRButtonUp,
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

func overlayWndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	hwndMapMu.RLock()
	e := hwndToEnt[hwnd]
	hwndMapMu.RUnlock()

	switch msg {
	case wmMouseAct:
		return maNoActivate
	case wmSyncState:
		if e != nil {
			e.syncPosition(hwnd)
			_, _, _ = procInvalidateRect.Call(hwnd, 0, 1)
		}
		return 0
	case wmTimer:
		if e != nil {
			e.syncPosition(hwnd)
		}
		return 0
	case wmPaint:
		if e != nil {
			e.paint(hwnd)
			return 0
		}
	case wmLButtonUp:
		if e != nil {
			x := int32(int16(lParam & 0xFFFF))
			y := int32(int16((lParam >> 16) & 0xFFFF))
			e.mu.Lock()
			stopR := e.stopRect
			pauseR := e.pauseRect
			resR := e.resRect
			canRes := e.state.CanResume
			canPause := e.state.CanPause
			vmKey := e.state.VMKey
			e.mu.Unlock()
			if ptInRect(x, y, stopR) && e.mgr.cb.OnStop != nil {
				go e.mgr.cb.OnStop(vmKey)
				return 0
			}
			if canRes && ptInRect(x, y, resR) && e.mgr.cb.OnResume != nil {
				go e.mgr.cb.OnResume(vmKey)
				return 0
			}
			if !canRes && canPause && ptInRect(x, y, pauseR) && e.mgr.cb.OnPause != nil {
				go e.mgr.cb.OnPause(vmKey)
				return 0
			}
		}
	case wmClose:
		if e != nil {
			e.mu.Lock()
			shield := e.shieldHwnd
			e.shieldHwnd = 0
			e.mu.Unlock()
			if shield != 0 {
				_, _, _ = procDestroyWindow.Call(shield)
			}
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
