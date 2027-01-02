//go:build windows

package sessionoverlay

import (
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	wmDestroy        = 0x0002
	wmQuit           = 0x0012
	pmRemove         = 0x0001
	wmPaint          = 0x000F
	wmClose          = 0x0010
	wmEraseBkgnd     = 0x0014
	wmSetCursor      = 0x0020
	wmMouseAct       = 0x0021
	wmTimer          = 0x0113
	wmMouseMove      = 0x0200
	wmLButtonDown    = 0x0201
	wmLButtonUp      = 0x0202
	wmRButtonDown    = 0x0204
	wmRButtonUp      = 0x0205
	wmMButtonDown    = 0x0207
	wmMButtonUp      = 0x0208
	wmMouseWheel     = 0x020A
	wmXButtonDown    = 0x020B
	wmXButtonUp      = 0x020C
	wmMouseHWheel    = 0x020E
	wmCaptureChanged = 0x0215
	wmMouseLeave     = 0x02A3
	wmDPIChanged     = 0x02E0

	wmSyncState   = 0x8003
	wmLockedClick = 0x8004
	wmOwnerEvent  = 0x8005

	maNoActivate = 3
	idcArrow     = 32512
	idcHand      = 32649

	wsPopup         = 0x80000000
	wsClipSibs      = 0x04000000
	wsExTopmost     = 0x00000008
	wsExTransparent = 0x00000020
	wsExToolWin     = 0x00000080
	wsExLayered     = 0x00080000
	wsExNoAct       = 0x08000000

	gwHwndPrev    = 3
	gwOwner       = 4
	hwndTopmost   = ^uintptr(0)
	hwndNoTopmost = ^uintptr(1)

	lwaAlpha      = 0x00000002
	ulwAlpha      = 0x00000002
	acSrcOver     = 0x00
	acSrcAlpha    = 0x01
	swpNoSize     = 0x0001
	swpNoMove     = 0x0002
	swpNoZOrder   = 0x0004
	swpNoActivate = 0x0010
	swpShowWindow = 0x0040
	swpNoOwnerZ   = 0x0200
	swHide        = 0
	tmeLeave      = 0x00000002

	dtLeft        = 0x00000000
	dtCenter      = 0x00000001
	dtVCenter     = 0x00000004
	dtSingleLine  = 0x00000020
	dtNoPrefix    = 0x00000800
	dtEndEllipsis = 0x00008000
	transparent   = 1

	spiGetClientAreaAnimation = 0x1042

	eventSystemForeground    = 0x0003
	eventSystemMoveSizeEnd   = 0x000B
	eventSystemMinimizeStart = 0x0016
	eventSystemMinimizeEnd   = 0x0017
	eventObjectShow          = 0x8002
	eventObjectLocation      = 0x800B

	timerSyncID     = 1
	timerFastMs     = 16
	timerDiscoverMs = 40
	timerBreathMs   = 100
	timerIdleMs     = 120
	tooltipHoverDur = 260 * time.Millisecond
)

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	gdi32    = syscall.NewLazyDLL("gdi32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")

	procRegisterClassExW      = user32.NewProc("RegisterClassExW")
	procCreateWindowExW       = user32.NewProc("CreateWindowExW")
	procDestroyWindow         = user32.NewProc("DestroyWindow")
	procDefWindowProcW        = user32.NewProc("DefWindowProcW")
	procGetMessageW           = user32.NewProc("GetMessageW")
	procPeekMessageW          = user32.NewProc("PeekMessageW")
	procTranslateMessage      = user32.NewProc("TranslateMessage")
	procDispatchMessageW      = user32.NewProc("DispatchMessageW")
	procPostMessageW          = user32.NewProc("PostMessageW")
	procPostQuitMessage       = user32.NewProc("PostQuitMessage")
	procBeginPaint            = user32.NewProc("BeginPaint")
	procEndPaint              = user32.NewProc("EndPaint")
	procDrawTextW             = user32.NewProc("DrawTextW")
	procSetTimer              = user32.NewProc("SetTimer")
	procKillTimer             = user32.NewProc("KillTimer")
	procShowWindow            = user32.NewProc("ShowWindow")
	procSetWindowPos          = user32.NewProc("SetWindowPos")
	procSetLayeredAttr        = user32.NewProc("SetLayeredWindowAttributes")
	procUpdateLayeredWindow   = user32.NewProc("UpdateLayeredWindow")
	procIsWindow              = user32.NewProc("IsWindow")
	procIsWindowVisible       = user32.NewProc("IsWindowVisible")
	procIsIconic              = user32.NewProc("IsIconic")
	procGetClientRect         = user32.NewProc("GetClientRect")
	procClientToScreen        = user32.NewProc("ClientToScreen")
	procGetCursorPos          = user32.NewProc("GetCursorPos")
	procEnumWindows           = user32.NewProc("EnumWindows")
	procGetForegroundWindow   = user32.NewProc("GetForegroundWindow")
	procGetWindow             = user32.NewProc("GetWindow")
	procGetWindowPID          = user32.NewProc("GetWindowThreadProcessId")
	procGetClassNameW         = user32.NewProc("GetClassNameW")
	procGetWindowLongPtr      = user32.NewProc("GetWindowLongPtrW")
	procSetWindowLongPtr      = user32.NewProc("SetWindowLongPtrW")
	procGetDpiForWindow       = user32.NewProc("GetDpiForWindow")
	procLoadCursorW           = user32.NewProc("LoadCursorW")
	procSetCursor             = user32.NewProc("SetCursor")
	procSetCapture            = user32.NewProc("SetCapture")
	procReleaseCapture        = user32.NewProc("ReleaseCapture")
	procTrackMouseEvent       = user32.NewProc("TrackMouseEvent")
	procGetDC                 = user32.NewProc("GetDC")
	procReleaseDC             = user32.NewProc("ReleaseDC")
	procSystemParametersInfoW = user32.NewProc("SystemParametersInfoW")
	procSetWinEventHook       = user32.NewProc("SetWinEventHook")
	procUnhookWinEvent        = user32.NewProc("UnhookWinEvent")

	procGetModuleHandleW = kernel32.NewProc("GetModuleHandleW")

	procCreateCompatibleDC    = gdi32.NewProc("CreateCompatibleDC")
	procDeleteDC              = gdi32.NewProc("DeleteDC")
	procCreateDIBSection      = gdi32.NewProc("CreateDIBSection")
	procCreateFontIndirectW   = gdi32.NewProc("CreateFontIndirectW")
	procEnumFontFamiliesExW   = gdi32.NewProc("EnumFontFamiliesExW")
	procGetTextExtentExPointW = gdi32.NewProc("GetTextExtentExPointW")
	procSelectObject          = gdi32.NewProc("SelectObject")
	procDeleteObject          = gdi32.NewProc("DeleteObject")
	procSetBkMode             = gdi32.NewProc("SetBkMode")
	procSetTextColor          = gdi32.NewProc("SetTextColor")
	procGdiFlush              = gdi32.NewProc("GdiFlush")

	classOnce       sync.Once
	className       string
	tipClassName    string
	shieldClassName string
	classSeq        atomic.Uint64

	hwndMapMu     sync.RWMutex
	hwndToEnt     = map[uintptr]*entry{}
	shieldToEnt   = map[uintptr]*entry{}
	winEventMu    sync.Mutex
	winEventHooks = map[uintptr]func(event uint32, hwnd uintptr, idObject, idChild int32){}

	wndProcCB       = syscall.NewCallback(overlayWndProc)
	passiveWndCB    = syscall.NewCallback(passiveWndProc)
	shieldWndProcCB = syscall.NewCallback(shieldWndProc)
	winEventCB      = syscall.NewCallback(winEventHookProc)
)

type winPoint struct{ X, Y int32 }
type winSize struct{ CX, CY int32 }
type winRect struct{ Left, Top, Right, Bottom int32 }

type blendFunction struct {
	BlendOp             byte
	BlendFlags          byte
	SourceConstantAlpha byte
	AlphaFormat         byte
}

type trackMouseStruct struct {
	CbSize      uint32
	DwFlags     uint32
	HwndTrack   uintptr
	DwHoverTime uint32
}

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

	mu     sync.Mutex
	state  State
	hwnd   uintptr
	closed bool
	done   chan struct{}

	// UI-thread-only fields (accessed exclusively on entry.run()'s OS thread).
	hwndSelf      uintptr
	tipHwnd       uintptr
	shieldHwnd    uintptr
	owner         uintptr
	hookPID       uint32
	discovery     ownerDiscovery
	unhookEvents  func()
	unhookFG      func()
	visible       bool
	tipVisible    bool
	tipText       string
	tipTargetZone hitZone
	tipHoverSince time.Time
	shieldVisible bool
	shieldRect    winRect

	clientOrigin winPoint
	clientW      int32
	clientH      int32
	dpi          int32
	layout       islandLayout
	pillScreenX  int32
	pillScreenY  int32
	lastWinX     int32
	lastWinY     int32
	lastCanvasW  int32
	lastCanvasH  int32
	statusLines  []string

	ctrl              *islandController
	dw                dwriteEngine
	canvas            dibSurface
	baseCache         islandBaseCache
	scratch           dibSurface
	tipCanvas         dibSurface
	measureValid      bool
	measureState      State
	measureDPI        int32
	measureClientW    int32
	cachedTitleW      int32
	cachedStatusCnt   int
	cachedStatusLines []string
	trackingMouse     bool
	timerMs           uint32
	lastPrefCheck     time.Time
	ownerEvtPost      atomic.Bool
}

func (e *entry) isDone() bool {
	select {
	case <-e.done:
		return true
	default:
		return false
	}
}

func (m *Manager) upsertPlatform(state State) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	e, ok := m.items[state.VMKey]
	if ok && !e.isDone() {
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
	if ok {
		delete(m.items, state.VMKey)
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
