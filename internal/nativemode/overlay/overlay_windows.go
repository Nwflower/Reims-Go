//go:build windows

package overlay

import (
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

const (
	wsPopup           = 0x80000000
	wsVisible         = 0x10000000
	wsExTopmost       = 0x00000008
	wsExToolWindow    = 0x00000080
	wsExLayered       = 0x00080000
	wsExNoActivate    = 0x08000000
	lwaAlpha          = 0x00000002
	swShow            = 5
	swShowNA          = 8
	swHide            = 0
	wmDestroy         = 0x0002
	wmPaint           = 0x000F
	wmKeyDown         = 0x0100
	wmLButtonUp       = 0x0202
	wmApp             = 0x8000
	wmOverlayUpdate   = wmApp + 1
	wmOverlayClose    = wmApp + 2
	vkTab             = 0x09
	vkReturn          = 0x0D
	vkEscape          = 0x1B
	vkSpace           = 0x20
	vkLeft            = 0x25
	vkRight           = 0x27
	vkControl         = 0x11
	vkShift           = 0x10
	vkMenu            = 0x12
	vkLWin            = 0x5B
	vkRWin            = 0x5C
	inputKeyboard     = 1
	keyEventFKeyUp    = 0x0002
	d2dErrRecreateTgt = int32(-2003238900) // 0x8899000C D2DERR_RECREATE_TARGET
)

var (
	user32Ovl               = syscall.NewLazyDLL("user32.dll")
	gdi32Ovl                = syscall.NewLazyDLL("gdi32.dll")
	kernel32Ovl             = syscall.NewLazyDLL("kernel32.dll")
	procRegClassExWOvl      = user32Ovl.NewProc("RegisterClassExW")
	procCreateWindowExWOvl  = user32Ovl.NewProc("CreateWindowExW")
	procDestroyWindowOvl    = user32Ovl.NewProc("DestroyWindow")
	procDefWindowProcWOvl   = user32Ovl.NewProc("DefWindowProcW")
	procShowWindowOvl       = user32Ovl.NewProc("ShowWindow")
	procSetLayeredAttrOvl   = user32Ovl.NewProc("SetLayeredWindowAttributes")
	procSetWindowPosOvl     = user32Ovl.NewProc("SetWindowPos")
	procSetForegroundOvl    = user32Ovl.NewProc("SetForegroundWindow")
	procSetFocusOvl         = user32Ovl.NewProc("SetFocus")
	procGetMessageWOvl      = user32Ovl.NewProc("GetMessageW")
	procTranslateMsgOvl     = user32Ovl.NewProc("TranslateMessage")
	procDispatchMsgWOvl     = user32Ovl.NewProc("DispatchMessageW")
	procPostMessageWOvl     = user32Ovl.NewProc("PostMessageW")
	procPostQuitMsgOvl      = user32Ovl.NewProc("PostQuitMessage")
	procBeginPaintOvl       = user32Ovl.NewProc("BeginPaint")
	procEndPaintOvl         = user32Ovl.NewProc("EndPaint")
	procInvalidateRectOvl   = user32Ovl.NewProc("InvalidateRect")
	procUpdateWindowOvl     = user32Ovl.NewProc("UpdateWindow")
	procFillRectOvl         = user32Ovl.NewProc("FillRect")
	procDrawTextWOvl        = user32Ovl.NewProc("DrawTextW")
	procEnumDisplayMonsOvl  = user32Ovl.NewProc("EnumDisplayMonitors")
	procGetDpiForWinOvl     = user32Ovl.NewProc("GetDpiForWindow")
	procSendInputOvl        = user32Ovl.NewProc("SendInput")
	procCreateSolidBrushOvl = gdi32Ovl.NewProc("CreateSolidBrush")
	procDeleteObjectOvl     = gdi32Ovl.NewProc("DeleteObject")
	procSetBkModeOvl        = gdi32Ovl.NewProc("SetBkMode")
	procSetTextColorOvl     = gdi32Ovl.NewProc("SetTextColor")
	procGetModuleHandleWOvl = kernel32Ovl.NewProc("GetModuleHandleW")
)

type ovlRect struct {
	Left, Top, Right, Bottom int32
}

type ovlPoint struct {
	X, Y int32
}

type ovlMsg struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      ovlPoint
}

type ovlWndClassExW struct {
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

type ovlPaintStruct struct {
	Hdc        uintptr
	FErase     int32
	RcPaint    ovlRect
	FRestore   int32
	FIncUpdate int32
	RGBRes     [32]byte
}

type ovlKeybdInput struct {
	Type  uint32
	_     uint32
	VK    uint16
	Scan  uint16
	Flags uint32
	Time  uint32
	Extra uintptr
	_     [8]byte
}

type updateReq struct {
	state CardState
	ack   chan error
}

// WindowManager owns the dedicated Win32 UI thread for per-monitor zero-DIB
// backdrops and the centered DPI-scaled software DirectWrite card (v1.5 §4.1).
type WindowManager struct {
	mu            sync.Mutex
	state         CardState
	paintState    CardState // UI-thread-only snapshot read by WM_PAINT
	cardHWND      uintptr
	backdrops     []uintptr
	pending       []updateReq
	paintedOK     bool
	paintCount    atomic.Uint64
	dw            swDWriteRenderer
	brushes       map[uintptr]uintptr // GDI fallback, UI thread only
	closed        bool
	onActionEvent func(ActionEvent)
	ready         chan error
	done          chan struct{}
}

// PaintCount reports how many synchronous WM_PAINT passes completed on the card.
func (wm *WindowManager) PaintCount() uint64 {
	if wm == nil {
		return 0
	}
	return wm.paintCount.Load()
}

// CardSessionGen returns the SessionGen bound to the currently displayed card.
func (wm *WindowManager) CardSessionGen() uint64 {
	if wm == nil {
		return 0
	}
	wm.mu.Lock()
	defer wm.mu.Unlock()
	return wm.state.SessionGen
}

var (
	ovlClassOnce sync.Once
	ovlClassSeq  atomic.Uint64
	ovlCardCls   string
	ovlBgCls     string
	ovlMapMu     sync.Mutex
	ovlByHWND    = make(map[uintptr]*WindowManager)
	ovlCardCB    = sync.OnceValue(func() uintptr { return syscall.NewCallback(cardWndProc) })
	ovlBgCB      = sync.OnceValue(func() uintptr { return syscall.NewCallback(bgWndProc) })
	monEnumMu    sync.Mutex
	monRects     []ovlRect
	monEnumCB    = sync.OnceValue(func() uintptr { return syscall.NewCallback(enumMonitorProc) })
)

func enumMonitorProc(_, _ uintptr, rectPtr *ovlRect, _ uintptr) uintptr {
	if rectPtr != nil {
		monRects = append(monRects, *rectPtr)
	}
	return 1
}

func enumerateMonitors() []ovlRect {
	monEnumMu.Lock()
	monRects = nil
	_, _, _ = procEnumDisplayMonsOvl.Call(0, 0, monEnumCB(), 0)
	out := append([]ovlRect(nil), monRects...)
	monRects = nil
	monEnumMu.Unlock()
	if len(out) == 0 {
		out = []ovlRect{{Left: 0, Top: 0, Right: 1920, Bottom: 1080}}
	}
	return out
}

// ReleaseHeldModifiers sends KEYEVENTF_KEYUP for standard modifier keys so
// opening an exit card over a borderless VM never leaves Ctrl/Shift/Alt stuck.
func ReleaseHeldModifiers() {
	keys := []uint16{vkControl, vkShift, vkMenu, vkLWin, vkRWin}
	inputs := make([]ovlKeybdInput, len(keys))
	for i, vk := range keys {
		inputs[i] = ovlKeybdInput{
			Type:  inputKeyboard,
			VK:    vk,
			Flags: keyEventFKeyUp,
		}
	}
	_, _, _ = procSendInputOvl.Call(
		uintptr(len(inputs)),
		uintptr(unsafe.Pointer(&inputs[0])),
		unsafe.Sizeof(inputs[0]),
	)
}

func ensureClasses() (string, string, uintptr) {
	hInst, _, _ := procGetModuleHandleWOvl.Call(0)
	ovlClassOnce.Do(func() {
		seq := ovlClassSeq.Add(1)
		ovlCardCls = fmt.Sprintf("ReimsNativeOverlayCard_%d", seq)
		ovlBgCls = fmt.Sprintf("ReimsNativeOverlayBackdrop_%d", seq)
		darkBrush, _, _ := procCreateSolidBrushOvl.Call(0x00121216)
		reg := func(name string, cb uintptr, br uintptr) {
			p, _ := syscall.UTF16PtrFromString(name)
			wc := ovlWndClassExW{
				LpfnWndProc:   cb,
				HInstance:     hInst,
				HbrBackground: br,
				LpszClassName: p,
			}
			wc.CbSize = uint32(unsafe.Sizeof(wc))
			_, _, _ = procRegClassExWOvl.Call(uintptr(unsafe.Pointer(&wc)))
		}
		reg(ovlCardCls, ovlCardCB(), darkBrush)
		reg(ovlBgCls, ovlBgCB(), darkBrush)
	})
	return ovlCardCls, ovlBgCls, hInst
}

// StartWindowManager spawns the dedicated Win32 overlay UI thread.
func StartWindowManager(onAction func(Action)) (*WindowManager, error) {
	var wrapped func(ActionEvent)
	if onAction != nil {
		wrapped = func(ev ActionEvent) { onAction(ev.Action) }
	}
	return StartWindowManagerWithEvents(wrapped)
}

// StartWindowManagerWithEvents spawns the dedicated Win32 overlay UI thread
// and delivers immutable ActionEvents whose SessionGen was captured
// synchronously on the UI thread at key/click time (P1-3).
func StartWindowManagerWithEvents(onAction func(ActionEvent)) (*WindowManager, error) {
	wm := &WindowManager{
		onActionEvent: onAction,
		ready:         make(chan error, 1),
		done:          make(chan struct{}),
	}
	go wm.uiLoop()
	if err := <-wm.ready; err != nil {
		return nil, err
	}
	return wm, nil
}

// Update replaces the displayed overlay state asynchronously.
func (wm *WindowManager) Update(state CardState) {
	_ = wm.UpdateSync(state)
}

// UpdateSync enqueues (state, ack) in strict FIFO order on the Win32 UI thread
// and returns ONLY AFTER that exact state has been applied and synchronously
// painted (when visible), preventing concurrent hide/show calls from masking an
// unpainted visible state.
func (wm *WindowManager) UpdateSync(state CardState) error {
	if wm == nil {
		return nil
	}
	ack := make(chan error, 1)
	wm.mu.Lock()
	if wm.closed {
		wm.mu.Unlock()
		return fmt.Errorf("overlay window manager is closed")
	}
	hwnd := wm.cardHWND
	if hwnd == 0 {
		wm.mu.Unlock()
		return fmt.Errorf("overlay window handle is not ready")
	}
	// Publish the update only if PostMessage succeeds. The UI thread takes
	// the same lock before draining pending requests.
	if ok, _, err := procPostMessageWOvl.Call(hwnd, wmOverlayUpdate, 0, 0); ok == 0 {
		wm.mu.Unlock()
		return fmt.Errorf("PostMessageW(wmOverlayUpdate): %w", err)
	}
	wm.pending = append(wm.pending, updateReq{state: state, ack: ack})
	wm.mu.Unlock()
	select {
	case err := <-ack:
		return err
	case <-wm.done:
		return fmt.Errorf("overlay UI thread exited before update completed")
	}
}

// Close requests destruction on the owning thread. A stalled UI must not
// block shutdown indefinitely, including concurrent calls to Close.
func (wm *WindowManager) Close() {
	deadline := time.Now().Add(2 * time.Second)
	if wm == nil {
		return
	}
	wm.mu.Lock()
	first, hwnd := !wm.closed, wm.cardHWND
	wm.closed = true
	wm.mu.Unlock()
	if first && hwnd != 0 {
		postClose(wm.done, deadline, func() bool {
			wm.mu.Lock()
			defer wm.mu.Unlock()
			if wm.cardHWND != hwnd {
				return true
			}
			ok, _, _ := procPostMessageWOvl.Call(hwnd, wmOverlayClose, 0, 0)
			return ok != 0
		})
	}
	timeout := time.NewTimer(max(0, time.Until(deadline)))
	defer timeout.Stop()
	select {
	case <-wm.done:
	case <-timeout.C:
	}
}

func postClose(done <-chan struct{}, deadline time.Time, post func() bool) {
	for attempt := 0; attempt < 6 && time.Now().Before(deadline); attempt++ {
		select {
		case <-done:
			return
		default:
		}
		if post() || attempt == 5 {
			return
		}
		timer := time.NewTimer(min(time.Millisecond<<attempt, max(0, time.Until(deadline))))
		select {
		case <-done:
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (wm *WindowManager) uiLoop() {
	defer close(wm.done)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	cardCls, bgCls, hInst := ensureClasses()
	cardClsPtr, _ := syscall.UTF16PtrFromString(cardCls)
	titlePtr, _ := syscall.UTF16PtrFromString("Reims Native Mode")
	hwnd, _, err := procCreateWindowExWOvl.Call(
		wsExTopmost|wsExToolWindow,
		uintptr(unsafe.Pointer(cardClsPtr)),
		uintptr(unsafe.Pointer(titlePtr)),
		wsPopup,
		0, 0, 560, 280,
		0, 0, hInst, 0,
	)
	if hwnd == 0 {
		wm.ready <- fmt.Errorf("CreateWindowExW overlay card: %w", err)
		return
	}

	// Create one zero-DIB layered backdrop per monitor (fail-closed if any fails).
	bgClsPtr, _ := syscall.UTF16PtrFromString(bgCls)
	bgTitlePtr, _ := syscall.UTF16PtrFromString("Reims Native Backdrop")
	mons := enumerateMonitors()
	var backdrops []uintptr
	for _, mr := range mons {
		bh, _, bErr := procCreateWindowExWOvl.Call(
			wsExTopmost|wsExToolWindow|wsExLayered|wsExNoActivate,
			uintptr(unsafe.Pointer(bgClsPtr)),
			uintptr(unsafe.Pointer(bgTitlePtr)),
			wsPopup,
			uintptr(mr.Left), uintptr(mr.Top),
			uintptr(mr.Right-mr.Left), uintptr(mr.Bottom-mr.Top),
			0, 0, hInst, 0,
		)
		if bh == 0 {
			for _, prev := range backdrops {
				_, _, _ = procDestroyWindowOvl.Call(prev)
			}
			_, _, _ = procDestroyWindowOvl.Call(hwnd)
			wm.ready <- fmt.Errorf("CreateWindowExW overlay backdrop: %w", bErr)
			return
		}
		_, _, _ = procSetLayeredAttrOvl.Call(bh, 0, 205, lwaAlpha)
		backdrops = append(backdrops, bh)
	}

	ovlMapMu.Lock()
	ovlByHWND[hwnd] = wm
	ovlMapMu.Unlock()
	wm.mu.Lock()
	wm.cardHWND = hwnd
	wm.backdrops = backdrops
	wm.mu.Unlock()
	wm.ready <- nil

	defer func() {
		wm.releaseBrushes()
		wm.dw.releaseAll()
		ovlMapMu.Lock()
		delete(ovlByHWND, hwnd)
		ovlMapMu.Unlock()
		for _, bh := range backdrops {
			_, _, _ = procDestroyWindowOvl.Call(bh)
		}
	}()

	var msg ovlMsg
	for {
		r, _, _ := procGetMessageWOvl.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		// A full queue can reject every close post. Observe the request as
		// soon as the UI thread drains even one queued message.
		wm.mu.Lock()
		closing := wm.closed && wm.cardHWND != 0
		wm.mu.Unlock()
		if closing {
			_, _, _ = procDestroyWindowOvl.Call(hwnd)
			continue
		}
		_, _, _ = procTranslateMsgOvl.Call(uintptr(unsafe.Pointer(&msg)))
		_, _, _ = procDispatchMsgWOvl.Call(uintptr(unsafe.Pointer(&msg)))
	}
}

func (wm *WindowManager) applyStateOnUIThread(hwnd uintptr) {
	wm.mu.Lock()
	queue := wm.pending
	wm.pending = nil
	backdrops := append([]uintptr(nil), wm.backdrops...)
	wm.mu.Unlock()

	for _, req := range queue {
		st := req.state
		wm.mu.Lock()
		wm.state = st
		wm.mu.Unlock()
		wm.paintState = st
		wm.paintedOK = false

		if st.Mode == ModeHidden {
			_, _, _ = procShowWindowOvl.Call(hwnd, swHide)
			for _, bh := range backdrops {
				_, _, _ = procShowWindowOvl.Call(bh, swHide)
			}
			// Release software Direct2D/DirectWrite render target during ActiveGuest
			// so steady-state agent memory returns to ~6-10 MiB (v1.5 §4.1).
			wm.dw.releaseTarget()
			req.ack <- nil
			continue
		}

		// Center 560x280 DPI-scaled card on primary monitor above zero-DIB backdrops.
		mons := enumerateMonitors()
		primary := mons[0]
		dpi, _, _ := procGetDpiForWinOvl.Call(hwnd)
		if dpi == 0 {
			dpi = 96
		}
		cardW := int32(560 * dpi / 96)
		cardH := int32(280 * dpi / 96)
		x := primary.Left + ((primary.Right-primary.Left)-cardW)/2
		y := primary.Top + ((primary.Bottom-primary.Top)-cardH)/2

		for _, bh := range backdrops {
			_, _, _ = procShowWindowOvl.Call(bh, swShowNA)
		}
		_, _, _ = procSetWindowPosOvl.Call(hwnd, ^uintptr(0), uintptr(x), uintptr(y), uintptr(cardW), uintptr(cardH), 0)
		if st.Mode == ModeProgress {
			_, _, _ = procShowWindowOvl.Call(hwnd, swShowNA)
		} else {
			ReleaseHeldModifiers()
			_, _, _ = procShowWindowOvl.Call(hwnd, swShow)
			_, _, _ = procSetForegroundOvl.Call(hwnd)
			_, _, _ = procSetFocusOvl.Call(hwnd)
		}
		_, _, _ = procInvalidateRectOvl.Call(hwnd, 0, 1)
		// Synchronously trigger WM_PAINT for THIS exact paired req.state.
		_, _, _ = procUpdateWindowOvl.Call(hwnd)
		if !wm.paintedOK {
			req.ack <- fmt.Errorf("overlay card did not complete synchronous WM_PAINT")
		} else {
			req.ack <- nil
		}
	}
}

func bgWndProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	r, _, _ := procDefWindowProcWOvl.Call(hwnd, msg, wParam, lParam)
	return r
}

func cardWndProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	ovlMapMu.Lock()
	wm := ovlByHWND[hwnd]
	ovlMapMu.Unlock()

	switch msg {
	case wmOverlayUpdate:
		if wm != nil {
			wm.applyStateOnUIThread(hwnd)
		}
		return 0
	case wmOverlayClose:
		_, _, _ = procDestroyWindowOvl.Call(hwnd)
		return 0
	case wmDestroy:
		if wm != nil {
			wm.mu.Lock()
			wm.cardHWND = 0
			wm.pending = nil
			wm.closed = true
			wm.mu.Unlock()
			wm.releaseBrushes()
		}
		_, _, _ = procPostQuitMsgOvl.Call(0)
		return 0
	case wmKeyDown:
		if wm != nil {
			var k KeyEvent
			switch wParam {
			case vkTab:
				k = KeyTab
			case vkLeft:
				k = KeyLeft
			case vkRight:
				k = KeyRight
			case vkReturn:
				k = KeyEnter
			case vkSpace:
				k = KeySpace
			case vkEscape:
				k = KeyEscape
			}
			if k != 0 {
				wm.dispatchInputAction(hwnd, func() Action {
					return wm.state.HandleKey(k)
				})
			}
		}
		return 0
	case wmLButtonUp:
		if wm != nil {
			x := int32(int16(lParam & 0xFFFF))
			y := int32(int16((lParam >> 16) & 0xFFFF))
			wm.dispatchInputAction(hwnd, func() Action {
				return wm.hitTestButtonLocked(hwnd, x, y)
			})
		}
		return 0
	case wmPaint:
		var ps ovlPaintStruct
		hdc, _, _ := procBeginPaintOvl.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
		if wm != nil && hdc != 0 {
			st := wm.paintState
			if !wm.dw.paint(hdc, ps.RcPaint, st) {
				wm.paintCardGDI(hdc, ps.RcPaint, st)
			}
			wm.paintedOK = true
			wm.paintCount.Add(1)
		}
		_, _, _ = procEndPaintOvl.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
		return 0
	}
	r, _, _ := procDefWindowProcWOvl.Call(hwnd, msg, wParam, lParam)
	return r
}

func buttonRectsForCard(rc ovlRect, count int) []ovlRect {
	if count <= 0 {
		return nil
	}
	pad := int32(24)
	gap := int32(12)
	btnH := int32(42)
	top := rc.Bottom - pad - btnH
	availW := (rc.Right - rc.Left) - 2*pad - gap*int32(count-1)
	if availW < int32(count)*60 {
		availW = int32(count) * 60
	}
	btnW := availW / int32(count)
	rects := make([]ovlRect, count)
	for i := 0; i < count; i++ {
		left := pad + int32(i)*(btnW+gap)
		rects[i] = ovlRect{Left: left, Top: top, Right: left + btnW, Bottom: top + btnH}
	}
	return rects
}

func (wm *WindowManager) dispatchInputAction(hwnd uintptr, compute func() Action) {
	wm.mu.Lock()
	act := compute()
	gen := wm.state.SessionGen
	wm.paintState = wm.state
	cb := wm.onActionEvent
	wm.mu.Unlock()
	_, _, _ = procInvalidateRectOvl.Call(hwnd, 0, 1)
	if act != ActionNone && cb != nil {
		go cb(ActionEvent{Action: act, SessionGen: gen})
	}
}

func (wm *WindowManager) hitTestButtonLocked(hwnd uintptr, x, y int32) Action {
	if len(wm.state.Buttons) == 0 {
		return ActionNone
	}
	dpi, _, _ := procGetDpiForWinOvl.Call(hwnd)
	if dpi == 0 {
		dpi = 96
	}
	rc := ovlRect{Right: int32(560 * dpi / 96), Bottom: int32(280 * dpi / 96)}
	rects := buttonRectsForCard(rc, len(wm.state.Buttons))
	for i, br := range rects {
		if x >= br.Left && x <= br.Right && y >= br.Top && y <= br.Bottom && wm.state.Buttons[i].Enabled {
			wm.state.FocusIndex = i
			return wm.state.Buttons[i].Action
		}
	}
	return ActionNone
}

func (wm *WindowManager) brush(color uintptr) uintptr {
	if br := wm.brushes[color]; br != 0 {
		return br
	}
	br, _, _ := procCreateSolidBrushOvl.Call(color)
	if br != 0 {
		if wm.brushes == nil {
			wm.brushes = make(map[uintptr]uintptr)
		}
		wm.brushes[color] = br
	}
	return br
}

func (wm *WindowManager) releaseBrushes() {
	for _, br := range wm.brushes {
		_, _, _ = procDeleteObjectOvl.Call(br)
	}
	wm.brushes = nil
}

func (wm *WindowManager) paintCardGDI(hdc uintptr, rc ovlRect, st CardState) {

	bg := wm.brush(0x001C1814)
	_, _, _ = procFillRectOvl.Call(hdc, uintptr(unsafe.Pointer(&rc)), bg)
	_, _, _ = procSetBkModeOvl.Call(hdc, 1) // TRANSPARENT
	_, _, _ = procSetTextColorOvl.Call(hdc, 0x00FFFFFF)

	drawText := func(text string, box ovlRect, flags uintptr) {
		if text == "" {
			return
		}
		u16, err := syscall.UTF16FromString(text)
		if err != nil || len(u16) == 0 {
			return
		}
		_, _, _ = procDrawTextWOvl.Call(hdc, uintptr(unsafe.Pointer(&u16[0])), uintptr(len(u16)-1), uintptr(unsafe.Pointer(&box)), flags)
	}

	drawText(st.Title, ovlRect{Left: 28, Top: 24, Right: rc.Right - 28, Bottom: 68}, 0x00000010)
	drawText(st.Detail, ovlRect{Left: 28, Top: 72, Right: rc.Right - 28, Bottom: 132}, 0x00000010)
	if st.Mode == ModeProgress {
		track := ovlRect{Left: 28, Top: 164, Right: rc.Right - 28, Bottom: 180}
		trackBr := wm.brush(0x0034302C)
		_, _, _ = procFillRectOvl.Call(hdc, uintptr(unsafe.Pointer(&track)), trackBr)
		fillW := (track.Right - track.Left) * int32(st.ProgressPct) / 100
		if fillW > 0 {
			fillRect := ovlRect{Left: track.Left, Top: track.Top, Right: track.Left + fillW, Bottom: track.Bottom}
			fillBr := wm.brush(0x00D87A3B)
			_, _, _ = procFillRectOvl.Call(hdc, uintptr(unsafe.Pointer(&fillRect)), fillBr)
		}
		drawText(fmt.Sprintf("%d%%", st.ProgressPct), ovlRect{Left: 28, Top: 190, Right: rc.Right - 28, Bottom: 224}, 0x00000010)
	} else {
		if st.SuspendNotice != "" {
			drawText(st.SuspendNotice, ovlRect{Left: 28, Top: 138, Right: rc.Right - 28, Bottom: 184}, 0x00000010)
		}
		rects := buttonRectsForCard(rc, len(st.Buttons))
		for i, btn := range st.Buttons {
			col := uintptr(0x0033302C)
			if !btn.Enabled {
				col = 0x00242220
			} else if i == st.FocusIndex {
				col = 0x00B8652B
				if btn.Danger {
					col = 0x002D2DB8
				}
			}
			br := wm.brush(col)
			_, _, _ = procFillRectOvl.Call(hdc, uintptr(unsafe.Pointer(&rects[i])), br)
			// DT_CENTER | DT_VCENTER | DT_SINGLELINE = 0x25
			drawText(btn.Label, rects[i], 0x25)
		}
	}
	_ = d2dErrRecreateTgt
}
