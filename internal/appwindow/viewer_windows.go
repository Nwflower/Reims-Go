//go:build windows

package appwindow

import (
	"context"
	"fmt"
	"image"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/Nwflower/reims-go/internal/thumb"
	"golang.org/x/sys/windows"
)

var (
	viewerUser32   = windows.NewLazySystemDLL("user32.dll")
	viewerGDI32    = windows.NewLazySystemDLL("gdi32.dll")
	viewerDWM      = windows.NewLazySystemDLL("dwmapi.dll")
	viewerKernel32 = windows.NewLazySystemDLL("kernel32.dll")

	viewerRegisterClass   = viewerUser32.NewProc("RegisterClassW")
	viewerCreateWindow    = viewerUser32.NewProc("CreateWindowExW")
	viewerDefWindowProc   = viewerUser32.NewProc("DefWindowProcW")
	viewerDestroyWindow   = viewerUser32.NewProc("DestroyWindow")
	viewerShowWindow      = viewerUser32.NewProc("ShowWindow")
	viewerUpdateWindow    = viewerUser32.NewProc("UpdateWindow")
	viewerGetMessage      = viewerUser32.NewProc("GetMessageW")
	viewerDispatchMessage = viewerUser32.NewProc("DispatchMessageW")
	viewerPostMessage     = viewerUser32.NewProc("PostMessageW")
	viewerPostQuitMessage = viewerUser32.NewProc("PostQuitMessage")
	viewerLoadCursor      = viewerUser32.NewProc("LoadCursorW")
	viewerInvalidateRect  = viewerUser32.NewProc("InvalidateRect")
	viewerGetClientRect   = viewerUser32.NewProc("GetClientRect")
	viewerGetWindowRect   = viewerUser32.NewProc("GetWindowRect")
	viewerSetWindowPos    = viewerUser32.NewProc("SetWindowPos")
	viewerSetWindowRegion = viewerUser32.NewProc("SetWindowRgn")
	viewerBeginPaint      = viewerUser32.NewProc("BeginPaint")
	viewerEndPaint        = viewerUser32.NewProc("EndPaint")
	viewerFillRect        = viewerUser32.NewProc("FillRect")
	viewerIsIconic        = viewerUser32.NewProc("IsIconic")
	viewerIsZoomed        = viewerUser32.NewProc("IsZoomed")
	viewerGetDpiForWindow = viewerUser32.NewProc("GetDpiForWindow")
	viewerGetKeyState     = viewerUser32.NewProc("GetKeyState")
	viewerMonitorFromRect = viewerUser32.NewProc("MonitorFromRect")
	viewerGetMonitorInfo  = viewerUser32.NewProc("GetMonitorInfoW")
	viewerSetCapture      = viewerUser32.NewProc("SetCapture")
	viewerGetCapture      = viewerUser32.NewProc("GetCapture")
	viewerReleaseCapture  = viewerUser32.NewProc("ReleaseCapture")
	viewerScreenToClient  = viewerUser32.NewProc("ScreenToClient")
	viewerClientToScreen  = viewerUser32.NewProc("ClientToScreen")
	viewerGetStockObject  = viewerGDI32.NewProc("GetStockObject")
	viewerSetStretchMode  = viewerGDI32.NewProc("SetStretchBltMode")
	viewerStretchDIBits   = viewerGDI32.NewProc("StretchDIBits")
	viewerCreateRectRgn   = viewerGDI32.NewProc("CreateRectRgn")
	viewerCreateRoundRgn  = viewerGDI32.NewProc("CreateRoundRectRgn")
	viewerCombineRgn      = viewerGDI32.NewProc("CombineRgn")
	viewerDeleteObject    = viewerGDI32.NewProc("DeleteObject")
	viewerSetDwmAttribute = viewerDWM.NewProc("DwmSetWindowAttribute")
	viewerMoveMemory      = viewerKernel32.NewProc("RtlMoveMemory")

	viewerClassOnce sync.Once
	viewerClassAtom uintptr
	viewerClassErr  error
	viewerModule    windows.Handle
	viewerWindows   sync.Map // HWND -> *nativeViewer
)

const (
	viewerWmDestroy        = 0x0002
	viewerWmSize           = 0x0005
	viewerWmSetFocus       = 0x0007
	viewerWmKillFocus      = 0x0008
	viewerWmPaint          = 0x000f
	viewerWmClose          = 0x0010
	viewerWmErase          = 0x0014
	viewerWmNCCalcSize     = 0x0083
	viewerWmNCHitTest      = 0x0084
	viewerWmNCPaint        = 0x0085
	viewerWmNCActivate     = 0x0086
	viewerWmNCLeftDown     = 0x00a1
	viewerWmKeyDown        = 0x0100
	viewerWmKeyUp          = 0x0101
	viewerWmSysKeyDown     = 0x0104
	viewerWmSysKeyUp       = 0x0105
	viewerWmSysCommand     = 0x0112
	viewerWmMouseMove      = 0x0200
	viewerWmLeftDown       = 0x0201
	viewerWmLeftUp         = 0x0202
	viewerWmRightDown      = 0x0204
	viewerWmRightUp        = 0x0205
	viewerWmMiddleDown     = 0x0207
	viewerWmMiddleUp       = 0x0208
	viewerWmMouseWheel     = 0x020a
	viewerWmCaptureChanged = 0x0215
	viewerWmEnterSizeMove  = 0x0231
	viewerWmExitSizeMove   = 0x0232
	viewerWmFrame          = 0x8001
	viewerWmStop           = 0x8002

	viewerHTClient      = 1
	viewerHTCaption     = 2
	viewerHTLeft        = 10
	viewerHTRight       = 11
	viewerHTTop         = 12
	viewerHTTopLeft     = 13
	viewerHTTopRight    = 14
	viewerHTBottom      = 15
	viewerHTBottomLeft  = 16
	viewerHTBottomRight = 17
)

type viewerClass struct {
	style       uint32
	windowProc  uintptr
	classExtra  int32
	windowExtra int32
	instance    windows.Handle
	icon        uintptr
	cursor      uintptr
	background  uintptr
	menuName    *uint16
	className   *uint16
}

type viewerPoint struct{ x, y int32 }
type viewerRect struct{ left, top, right, bottom int32 }

type viewerMonitorInfo struct {
	size          uint32
	monitor, work viewerRect
	flags         uint32
}

type viewerMessage struct {
	hwnd           uintptr
	message        uint32
	wParam, lParam uintptr
	time           uint32
	point          viewerPoint
	private        uint32
}

type viewerPaint struct {
	dc      uintptr
	erase   int32
	rect    viewerRect
	restore int32
	update  int32
	padding [32]byte
}

type viewerBitmapHeader struct {
	size          uint32
	width, height int32
	planes, bits  uint16
	compression   uint32
	imageSize     uint32
	xPPM, yPPM    int32
	colorsUsed    uint32
	colorsNeeded  uint32
}

type viewerBitmap struct {
	width, height int
	tag           uint64
	image         *thumb.BGRA
	shape         viewerShape
	moveEpoch     uint64
}

type viewerRegion struct {
	client, frame, outline image.Rectangle
	radius                 image.Point
}

type nativeViewer struct {
	hwnd    uintptr
	options ViewerOptions

	// Swap transfers exclusive ownership. Only the message loop may
	// recycle a bitmap that has been selected for painting.
	latest  atomic.Pointer[viewerBitmap]
	spare   atomic.Pointer[thumb.BGRA]
	pending atomic.Bool
	move    atomic.Uint64 // Odd during a native move or resize.
	postMu  sync.Mutex
	closed  bool

	// The message loop owns these fields. Inputs use the bitmap that was painted.
	bitmap    *viewerBitmap
	displayed *viewerBitmap
	imageRect image.Rectangle
	region    viewerRegion
	keys      map[uint32]bool
	buttons   [3]bool
	lastMouse ViewerEvent
}

func registerViewerClass() (uintptr, error) {
	viewerClassOnce.Do(func() {
		viewerClassErr = windows.GetModuleHandleEx(windows.GET_MODULE_HANDLE_EX_FLAG_UNCHANGED_REFCOUNT, nil, &viewerModule)
		if viewerClassErr != nil {
			return
		}
		cursor, _, _ := viewerLoadCursor.Call(0, 32512) // IDC_ARROW
		className, _ := windows.UTF16PtrFromString("ReimsGoAppWindowClass")
		class := viewerClass{
			windowProc: windows.NewCallback(viewerWindowProc),
			instance:   viewerModule,
			cursor:     cursor,
			className:  className,
		}
		atom, _, err := viewerRegisterClass.Call(uintptr(unsafe.Pointer(&class)))
		if atom == 0 {
			viewerClassErr = fmt.Errorf("register app-window viewer: %w", err)
			return
		}
		viewerClassAtom = atom
	})
	return viewerClassAtom, viewerClassErr
}

// RunViewer owns a native window until the user closes it or the context is canceled.
func RunViewer(ctx context.Context, opts ViewerOptions) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if opts.Title == "" {
		opts.Title = "Reims-Go"
	}
	title, err := windows.UTF16PtrFromString(opts.Title)
	if err != nil {
		return fmt.Errorf("invalid app-window title: %w", err)
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	class, err := registerViewerClass()
	if err != nil {
		return err
	}
	first := makeViewerBitmap(opts.Initial)
	opts.Initial = ViewerFrame{}
	v := &nativeViewer{options: opts, keys: make(map[uint32]bool)}
	width, height := 900, 640
	if first != nil {
		v.bitmap = first
		size := fitViewerFrame(min(first.width, 920), min(first.height, 680), first.width, first.height)
		width, height = size.Dx(), size.Dy()
	}
	hwnd, _, callErr := viewerCreateWindow.Call(
		0x00040000, class, uintptr(unsafe.Pointer(title)), 0x00cf0000, // WS_EX_APPWINDOW, WS_OVERLAPPEDWINDOW
		0x80000000, 0x80000000, uintptr(width), uintptr(height), // CW_USEDEFAULT for x and y
		0, 0, uintptr(viewerModule), 0,
	)
	if hwnd == 0 {
		return fmt.Errorf("create app-window viewer: %w", callErr)
	}
	v.hwnd = hwnd
	viewerWindows.Store(hwnd, v)
	defer viewerWindows.Delete(hwnd)
	configureViewerFrame(hwnd)
	v.updateRegion()

	work, cancel := context.WithCancel(ctx)
	var workers sync.WaitGroup
	defer func() {
		v.stopPosting()
		cancel()
		workers.Wait()
	}()
	workers.Go(func() {
		<-work.Done()
		v.post(viewerWmStop)
	})
	if opts.Frame != nil {
		workers.Go(func() { v.pollFrames(work) })
	}
	viewerShowWindow.Call(hwnd, 5) // SW_SHOW
	viewerInvalidateRect.Call(hwnd, 0, 0)
	viewerUpdateWindow.Call(hwnd)

	var msg viewerMessage
	for {
		status, _, err := viewerGetMessage.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		switch int32(status) {
		case -1:
			v.releaseInputs()
			viewerWindows.Delete(hwnd)
			v.destroy()
			return fmt.Errorf("read app-window messages: %w", err)
		case 0:
			return nil
		}
		viewerDispatchMessage.Call(uintptr(unsafe.Pointer(&msg)))
	}
}

func configureViewerFrame(hwnd uintptr) {
	// Retain overlapped-window behavior and calculate the entire window as client area.
	viewerSetWindowPos.Call(hwnd, 0, 0, 0, 0, 0, 0x37) // SWP_FRAMECHANGED | NOACTIVATE | NOZORDER | NOMOVE | NOSIZE
	color := uint32(0xfffffffe)                        // DWMWA_COLOR_NONE
	result, _, _ := viewerSetDwmAttribute.Call(hwnd, 34, uintptr(unsafe.Pointer(&color)), unsafe.Sizeof(color))
	if int32(result) < 0 {
		policy := uint32(1) // DWMNCRP_DISABLED on builds without DWMWA_BORDER_COLOR.
		viewerSetDwmAttribute.Call(hwnd, 2, uintptr(unsafe.Pointer(&policy)), unsafe.Sizeof(policy))
	}
	corner := uint32(1) // DWMWCP_DONOTROUND, so the host frame does not clip guest pixels.
	viewerSetDwmAttribute.Call(hwnd, 33, uintptr(unsafe.Pointer(&corner)), unsafe.Sizeof(corner))
}

func fitViewerMaximizedClient(hwnd, rect uintptr) {
	if zoomed, _, _ := viewerIsZoomed.Call(hwnd); zoomed == 0 || rect == 0 {
		return
	}
	// The maximized outer frame extends past the work area. Keep the app's pixels inside it.
	monitor, _, _ := viewerMonitorFromRect.Call(rect, 2) // MONITOR_DEFAULTTONEAREST
	info := viewerMonitorInfo{size: uint32(unsafe.Sizeof(viewerMonitorInfo{}))}
	if ok, _, _ := viewerGetMonitorInfo.Call(monitor, uintptr(unsafe.Pointer(&info))); ok != 0 {
		viewerMoveMemory.Call(rect, uintptr(unsafe.Pointer(&info.work)), unsafe.Sizeof(info.work))
	}
}

func makeViewerBitmap(frame ViewerFrame) *viewerBitmap {
	if frame.Image == nil || frame.Image.Bounds().Empty() {
		return nil
	}
	bounds := frame.Image.Bounds()
	return &viewerBitmap{width: bounds.Dx(), height: bounds.Dy(), tag: frame.Tag, image: frame.Image, shape: frame.shape}
}

func (b *viewerBitmap) mapRect(rect, area image.Rectangle) image.Rectangle {
	point := func(p image.Point) image.Point {
		return area.Min.Add(image.Pt(p.X*area.Dx()/b.width, p.Y*area.Dy()/b.height))
	}
	return image.Rectangle{Min: point(rect.Min), Max: point(rect.Max)}
}

func (v *nativeViewer) updateRegion() {
	bitmap := v.bitmap
	if bitmap == nil || bitmap.shape.outline.Empty() {
		return
	}
	var client, outer viewerRect
	var origin viewerPoint
	viewerGetClientRect.Call(v.hwnd, uintptr(unsafe.Pointer(&client)))
	viewerGetWindowRect.Call(v.hwnd, uintptr(unsafe.Pointer(&outer)))
	viewerClientToScreen.Call(v.hwnd, uintptr(unsafe.Pointer(&origin)))
	width, height := int(client.right), int(client.bottom)
	area := fitViewerFrame(width, height, bitmap.width, bitmap.height)
	if area.Empty() {
		return
	}
	offset := image.Pt(int(origin.x-outer.left), int(origin.y-outer.top))
	area = area.Add(offset)
	outline := bitmap.mapRect(bitmap.shape.outline, area)
	radius := bitmap.shape.radius
	region := viewerRegion{
		client: image.Rect(0, 0, width, height).Add(offset), frame: area, outline: outline,
		radius: image.Pt(
			min(outline.Dx()/2, max(1, radius.X*area.Dx()/bitmap.width)),
			min(outline.Dy()/2, max(1, radius.Y*area.Dy()/bitmap.height)),
		),
	}
	if region == v.region || region.radius.X == 0 || region.radius.Y == 0 {
		return
	}
	previous := v.region
	v.region = region
	if !region.apply(v.hwnd) {
		v.region = previous
	}
}

func (r viewerRegion) apply(hwnd uintptr) bool {
	rectRegion := func(rect image.Rectangle) uintptr {
		handle, _, _ := viewerCreateRectRgn.Call(uintptr(rect.Min.X), uintptr(rect.Min.Y), uintptr(rect.Max.X), uintptr(rect.Max.Y))
		return handle
	}
	full, corners := rectRegion(r.client), rectRegion(r.frame)
	outline := r.outline
	rounded, _, _ := viewerCreateRoundRgn.Call(
		uintptr(outline.Min.X), uintptr(outline.Min.Y), uintptr(outline.Max.X), uintptr(outline.Max.Y),
		uintptr(2*r.radius.X), uintptr(2*r.radius.Y),
	)
	defer viewerDeleteObject.Call(corners)
	defer viewerDeleteObject.Call(rounded)
	// Remove only the pixels between the captured rectangle and the rounded guest outline.
	// Keep the client area used for letterboxing and for Windows edge resizing.
	if full != 0 && corners != 0 && rounded != 0 {
		const difference = 4 // RGN_DIFF
		cut, _, _ := viewerCombineRgn.Call(corners, corners, rounded, difference)
		if cut != 0 {
			shape, _, _ := viewerCombineRgn.Call(full, full, corners, difference)
			if shape != 0 {
				if ok, _, _ := viewerSetWindowRegion.Call(hwnd, full, 1); ok != 0 {
					return true // Windows now owns full.
				}
			}
		}
	}
	viewerDeleteObject.Call(full)
	return false
}

func (v *nativeViewer) post(message uintptr) bool {
	v.postMu.Lock()
	defer v.postMu.Unlock()
	if v.closed {
		return false
	}
	ok, _, _ := viewerPostMessage.Call(v.hwnd, message, 0, 0)
	return ok != 0
}

func (v *nativeViewer) stopPosting() {
	v.postMu.Lock()
	v.closed = true
	v.postMu.Unlock()
}

func (v *nativeViewer) destroy() {
	v.stopPosting()
	viewerDestroyWindow.Call(v.hwnd)
}

// Only the message thread selects a frame. The previously displayed bitmap
// still supplies input geometry until paint succeeds, but no longer owns pixels.
func (v *nativeViewer) acceptLatest() bool {
	bitmap := v.latest.Swap(nil)
	if bitmap == nil {
		return false
	}
	if epoch := v.move.Load(); epoch%2 != 0 || bitmap.moveEpoch != epoch {
		v.spare.Store(bitmap.image)
		return false
	}
	old := v.bitmap
	v.bitmap = bitmap
	if old != nil {
		v.spare.Store(old.image)
		old.image = nil
	}
	return true
}

func (v *nativeViewer) publish(bitmap *viewerBitmap) {
	if skipped := v.latest.Swap(bitmap); skipped != nil {
		v.spare.CompareAndSwap(nil, skipped.image)
	}
}

func (v *nativeViewer) pollFrames(ctx context.Context) {
	ticker := time.NewTicker(125 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		epoch := v.move.Load()
		if iconic, _, _ := viewerIsIconic.Call(v.hwnd); iconic == 0 && epoch%2 == 0 {
			reuse := v.spare.Swap(nil)
			frame, err := v.options.Frame(ctx, reuse)
			if ctx.Err() != nil {
				return
			}
			// A failed capture keeps the last painted frame until the next poll.
			if err != nil || frame.Image == nil {
				v.spare.CompareAndSwap(nil, reuse)
				continue
			}
			if v.move.Load() != epoch {
				v.spare.CompareAndSwap(nil, frame.Image)
				continue
			}
			if bitmap := makeViewerBitmap(frame); bitmap != nil {
				bitmap.moveEpoch = epoch
				v.publish(bitmap)
				if !v.pending.Swap(true) && !v.post(viewerWmFrame) {
					v.pending.Store(false)
				}
			}
		}
	}
}

func fitViewerFrame(width, height, frameWidth, frameHeight int) image.Rectangle {
	if width <= 0 || height <= 0 || frameWidth <= 0 || frameHeight <= 0 {
		return image.Rectangle{}
	}
	w, h := width, height
	if width*frameHeight <= height*frameWidth {
		h = max(1, width*frameHeight/frameWidth)
	} else {
		w = max(1, height*frameWidth/frameHeight)
	}
	x, y := (width-w)/2, (height-h)/2
	return image.Rect(x, y, x+w, y+h)
}

func (v *nativeViewer) paint() {
	var ps viewerPaint
	dc, _, _ := viewerBeginPaint.Call(v.hwnd, uintptr(unsafe.Pointer(&ps)))
	defer viewerEndPaint.Call(v.hwnd, uintptr(unsafe.Pointer(&ps)))
	if dc == 0 {
		return
	}
	var client viewerRect
	viewerGetClientRect.Call(v.hwnd, uintptr(unsafe.Pointer(&client)))
	brush, _, _ := viewerGetStockObject.Call(4) // BLACK_BRUSH
	bitmap := v.bitmap
	if bitmap == nil {
		viewerFillRect.Call(dc, uintptr(unsafe.Pointer(&client)), brush)
		return
	}
	area := fitViewerFrame(int(client.right), int(client.bottom), bitmap.width, bitmap.height)
	if area.Empty() {
		return
	}
	for _, bar := range [...]viewerRect{
		{0, 0, client.right, int32(area.Min.Y)},
		{0, int32(area.Max.Y), client.right, client.bottom},
		{0, int32(area.Min.Y), int32(area.Min.X), int32(area.Max.Y)},
		{int32(area.Max.X), int32(area.Min.Y), client.right, int32(area.Max.Y)},
	} {
		if bar.right > bar.left && bar.bottom > bar.top {
			viewerFillRect.Call(dc, uintptr(unsafe.Pointer(&bar)), brush)
		}
	}
	header := viewerBitmapHeader{
		size: uint32(unsafe.Sizeof(viewerBitmapHeader{})), width: int32(bitmap.width), height: -int32(bitmap.height),
		planes: 1, bits: 32,
	}
	viewerSetStretchMode.Call(dc, 3) // COLORONCOLOR
	rows, _, _ := viewerStretchDIBits.Call(
		dc, uintptr(area.Min.X), uintptr(area.Min.Y), uintptr(area.Dx()), uintptr(area.Dy()),
		0, 0, uintptr(bitmap.width), uintptr(bitmap.height),
		uintptr(unsafe.Pointer(&bitmap.image.Pix[0])), uintptr(unsafe.Pointer(&header)), 0, 0x00cc0020, // SRCCOPY
	)
	if int32(rows) != -1 && rows != 0 {
		v.displayed, v.imageRect = bitmap, area
	}
}
