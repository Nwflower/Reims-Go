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
	wmMouseAct    = 0x0021
	wmTimer       = 0x0113
	wmLButtonUp   = 0x0202
	wmSyncState   = 0x8003
	maNoActivate  = 3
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
	procGetModuleHandleW = kernel32.NewProc("GetModuleHandleW")
	procCreateSolidBrush = gdi32.NewProc("CreateSolidBrush")
	procCreateFontW      = gdi32.NewProc("CreateFontW")
	procSelectObject     = gdi32.NewProc("SelectObject")
	procDeleteObject     = gdi32.NewProc("DeleteObject")
	procSetBkMode        = gdi32.NewProc("SetBkMode")
	procSetTextColor     = gdi32.NewProc("SetTextColor")

	classOnce  sync.Once
	className  string
	classSeq   atomic.Uint64
	hwndMapMu  sync.RWMutex
	hwndToEnt  = map[uintptr]*entry{}
	wndProcCB  = syscall.NewCallback(overlayWndProc)
	enumFindCB = syscall.NewCallback(enumFindOwnerProc)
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

	mu       sync.Mutex
	state    State
	hwnd     uintptr
	owner    uintptr
	visible  bool
	lastX    int32
	lastY    int32
	stopRect winRect
	resRect  winRect
	closed   bool
	done     chan struct{}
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

func ensureOverlayClass() (string, uintptr) {
	hInst, _, _ := procGetModuleHandleW.Call(0)
	classOnce.Do(func() {
		className = fmt.Sprintf("ReimsGoAgentSessionOverlay_%d", classSeq.Add(1))
		clsPtr, _ := syscall.UTF16PtrFromString(className)
		wc := wndClassExW{
			LpfnWndProc:   wndProcCB,
			HInstance:     hInst,
			LpszClassName: clsPtr,
		}
		wc.CbSize = uint32(unsafe.Sizeof(wc))
		_, _, _ = procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	})
	return className, hInst
}

func (e *entry) run() {
	defer close(e.done)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	cls, hInst := ensureOverlayClass()
	clsPtr, _ := syscall.UTF16PtrFromString(cls)
	titlePtr, _ := syscall.UTF16PtrFromString("Reims-Go Agent Session")

	const width, height = 440, 58
	hwnd, _, _ := procCreateWindowExW.Call(
		wsExLayered|wsExToolWin|wsExNoAct,
		uintptr(unsafe.Pointer(clsPtr)),
		uintptr(unsafe.Pointer(titlePtr)),
		wsPopup|wsClipSibs,
		0, 0, width, height,
		0, 0, hInst, 0,
	)
	if hwnd == 0 {
		return
	}
	_, _, _ = procSetLayeredAttr.Call(hwnd, 0, 240, lwaAlpha)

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
	alreadyClosed := e.closed
	e.mu.Unlock()
	if alreadyClosed {
		_, _, _ = procDestroyWindow.Call(hwnd)
		return
	}

	_, _, _ = procSetTimer.Call(hwnd, timerSyncID, 200, 0)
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
	const width, height int32 = 440, 58
	x := origin.X + max(int32(8), cr.Right-width-16)
	y := origin.Y + 36
	e.mu.Lock()
	moved := !e.visible || x != e.lastX || y != e.lastY
	e.lastX, e.lastY = x, y
	wasHidden := !e.visible
	e.visible = true
	e.mu.Unlock()
	if moved {
		flags := uintptr(swpNoSize | swpNoZOrder | swpNoActivate | swpNoOwnerZ)
		if wasHidden {
			flags |= swpShowWindow
		}
		_, _, _ = procSetWindowPos.Call(hwnd, 0, uintptr(x), uintptr(y), 0, 0, flags)
	}
}

func (e *entry) hide(hwnd uintptr) {
	e.mu.Lock()
	wasVisible := e.visible
	e.visible = false
	e.mu.Unlock()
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
	textRight := stopRect.Left - 8
	if st.CanResume {
		resRect = winRect{Left: stopRect.Left - 62, Top: 14, Right: stopRect.Left - 8, Bottom: 42}
		textRight = resRect.Left - 8
	}
	e.mu.Lock()
	e.stopRect = stopRect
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

	// Draw Resume button when paused.
	if st.CanResume {
		brRes, _, _ := procCreateSolidBrush.Call(resBg)
		_, _, _ = procFillRect.Call(hdc, uintptr(unsafe.Pointer(&resRect)), brRes)
		_, _, _ = procDeleteObject.Call(brRes)
		drawWinText(hdc, st.ResumeLabel, &resRect, dtCenter|dtVCenter|dtSingleLine)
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
			resR := e.resRect
			canRes := e.state.CanResume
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
		}
	case wmClose:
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
