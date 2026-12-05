//go:build windows

package appwindow

import (
	"context"
	"fmt"
	"image"
	"image/draw"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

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
	pixels        []byte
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

	latest  atomic.Pointer[viewerBitmap]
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
		v.latest.Store(first)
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

func (v *nativeViewer) hitTest(point viewerPoint) uintptr {
	hwnd := v.hwnd
	var bounds viewerRect
	if ok, _, _ := viewerGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&bounds))); ok == 0 {
		return viewerHTClient
	}
	if zoomed, _, _ := viewerIsZoomed.Call(hwnd); zoomed == 0 {
		if hit := viewerResizeHit(bounds, point, viewerScale(hwnd, 5)); hit != viewerHTClient {
			return hit
		}
	}
	if v.displayed == nil || v.holdingButton() {
		return viewerHTClient
	}
	if ok, _, _ := viewerScreenToClient.Call(hwnd, uintptr(unsafe.Pointer(&point))); ok == 0 {
		return viewerHTClient
	}
	return viewerCaptionHit(v.displayed, v.imageRect, image.Pt(int(point.x), int(point.y)))
}

func viewerCaptionHit(bitmap *viewerBitmap, area image.Rectangle, point image.Point) uintptr {
	if point.In(area) && point.In(bitmap.mapRect(bitmap.shape.caption, area)) {
		return viewerHTCaption
	}
	return viewerHTClient
}

func viewerScale(hwnd uintptr, logical int32) int32 {
	dpi, _, _ := viewerGetDpiForWindow.Call(hwnd)
	if dpi == 0 {
		return logical
	}
	return max(1, (logical*int32(dpi)+48)/96)
}

func viewerResizeHit(bounds viewerRect, point viewerPoint, edge int32) uintptr {
	if point.x < bounds.left || point.x >= bounds.right || point.y < bounds.top || point.y >= bounds.bottom {
		return viewerHTClient
	}
	left, right := point.x < bounds.left+edge, point.x >= bounds.right-edge
	switch {
	case point.y < bounds.top+edge:
		if left {
			return viewerHTTopLeft
		}
		if right {
			return viewerHTTopRight
		}
		return viewerHTTop
	case point.y >= bounds.bottom-edge:
		if left {
			return viewerHTBottomLeft
		}
		if right {
			return viewerHTBottomRight
		}
		return viewerHTBottom
	case left:
		return viewerHTLeft
	case right:
		return viewerHTRight
	default:
		return viewerHTClient
	}
}

func makeViewerBitmap(frame ViewerFrame) *viewerBitmap {
	if frame.Image == nil || frame.Image.Bounds().Empty() {
		return nil
	}
	bounds := frame.Image.Bounds()
	rgba := image.NewRGBA(image.Rect(0, 0, bounds.Dx(), bounds.Dy()))
	draw.Draw(rgba, rgba.Bounds(), frame.Image, bounds.Min, draw.Src)
	for i := 0; i < len(rgba.Pix); i += 4 {
		rgba.Pix[i], rgba.Pix[i+2] = rgba.Pix[i+2], rgba.Pix[i]
	}
	return &viewerBitmap{width: bounds.Dx(), height: bounds.Dy(), tag: frame.Tag, pixels: rgba.Pix, shape: frame.shape}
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
			frame, err := v.options.Frame(ctx)
			if ctx.Err() != nil {
				return
			}
			// A failed capture keeps the last painted frame until the next poll.
			if err == nil && v.move.Load() == epoch {
				if bitmap := makeViewerBitmap(frame); bitmap != nil {
					bitmap.moveEpoch = epoch
					v.latest.Store(bitmap)
					if !v.pending.Swap(true) && !v.post(viewerWmFrame) {
						v.pending.Store(false)
					}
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
		uintptr(unsafe.Pointer(&bitmap.pixels[0])), uintptr(unsafe.Pointer(&header)), 0, 0x00cc0020, // SRCCOPY
	)
	if int32(rows) != -1 && rows != 0 {
		v.displayed, v.imageRect = bitmap, area
	}
}

func viewerWindowProc(hwnd uintptr, message uint32, wParam, lParam uintptr) uintptr {
	if message == viewerWmNCCalcSize {
		fitViewerMaximizedClient(hwnd, lParam)
		return 0
	}
	entry, ok := viewerWindows.Load(hwnd)
	if !ok {
		result, _, _ := viewerDefWindowProc.Call(hwnd, uintptr(message), wParam, lParam)
		return result
	}
	v := entry.(*nativeViewer)
	switch message {
	case viewerWmNCHitTest:
		return v.hitTest(viewerMessagePoint(lParam))
	case viewerWmNCPaint:
		return 0
	case viewerWmNCActivate:
		// Let Windows update activation without repainting the nonclient frame.
		result, _, _ := viewerDefWindowProc.Call(hwnd, uintptr(message), wParam, ^uintptr(0))
		return result
	case viewerWmFrame:
		v.pending.Store(false)
		bitmap, epoch := v.latest.Load(), v.move.Load()
		if bitmap == nil || epoch%2 != 0 || bitmap.moveEpoch != epoch {
			return 0
		}
		v.bitmap = bitmap
		v.updateRegion()
		viewerInvalidateRect.Call(hwnd, 0, 0)
	case viewerWmEnterSizeMove:
		if v.move.Load()%2 == 0 {
			v.move.Add(1)
		}
	case viewerWmExitSizeMove:
		if v.move.Load()%2 != 0 {
			v.move.Add(1)
		}
	case viewerWmSize:
		// Release a guest drag before changing its coordinate map. A system resize owns its own capture.
		if v.holdingButton() {
			v.releaseButtons()
			v.releaseCaptureIfIdle()
		}
		v.imageRect = image.Rectangle{}
		v.updateRegion()
		viewerInvalidateRect.Call(hwnd, 0, 0)
	case viewerWmPaint:
		v.paint()
	case viewerWmErase:
		return 1
	case viewerWmClose:
		v.releaseInputs()
		v.emit(ViewerEvent{Kind: ViewerClose})
		v.destroy()
	case viewerWmStop:
		v.destroy()
	case viewerWmDestroy:
		v.stopPosting()
		v.releaseInputs()
		viewerPostQuitMessage.Call(0)
	case viewerWmSetFocus:
		v.emit(ViewerEvent{Kind: ViewerFocus, FrameTag: v.frameTag(), Down: true})
	case viewerWmKillFocus:
		v.releaseInputs()
		v.emit(ViewerEvent{Kind: ViewerFocus, FrameTag: v.frameTag()})
	case viewerWmCaptureChanged:
		v.releaseButtons()
	case viewerWmMouseMove:
		v.pointer(ViewerMouseMove, viewerMessagePoint(lParam), 0, 0, false)
	case viewerWmLeftDown, viewerWmLeftUp:
		point := viewerMessagePoint(lParam)
		if message == viewerWmLeftDown {
			if state, _, _ := viewerGetKeyState.Call(0x12); int16(state) < 0 && v.moveWindow(point) { // VK_MENU
				return 0
			}
		}
		v.pointer(ViewerMouseButton, point, 0, 0, message == viewerWmLeftDown)
	case viewerWmRightDown, viewerWmRightUp:
		v.pointer(ViewerMouseButton, viewerMessagePoint(lParam), 1, 0, message == viewerWmRightDown)
	case viewerWmMiddleDown, viewerWmMiddleUp:
		v.pointer(ViewerMouseButton, viewerMessagePoint(lParam), 2, 0, message == viewerWmMiddleDown)
	case viewerWmMouseWheel:
		point := viewerMessagePoint(lParam)
		if ok, _, _ := viewerScreenToClient.Call(hwnd, uintptr(unsafe.Pointer(&point))); ok != 0 {
			v.pointer(ViewerMouseWheel, point, 0, int(int16(wParam>>16)), false)
		}
	case viewerWmSysKeyDown, viewerWmSysKeyUp, viewerWmKeyDown, viewerWmKeyUp:
		if message == viewerWmSysKeyDown && lParam&(1<<29) != 0 {
			switch wParam {
			case 0x73: // Alt+F4
				result, _, _ := viewerDefWindowProc.Call(hwnd, uintptr(message), wParam, lParam)
				return result
			case ' ': // Alt+Space opens the native system menu, including Move.
				v.releaseInputs()
				result, _, _ := viewerDefWindowProc.Call(hwnd, viewerWmSysCommand, 0xf100, ' ') // SC_KEYMENU
				return result
			}
		}
		v.key(uint32(wParam), message == viewerWmKeyDown || message == viewerWmSysKeyDown)
	default:
		result, _, _ := viewerDefWindowProc.Call(hwnd, uintptr(message), wParam, lParam)
		return result
	}
	return 0
}

func (v *nativeViewer) moveWindow(point viewerPoint) bool {
	if !image.Pt(int(point.x), int(point.y)).In(v.imageRect) ||
		int(point.y)-v.imageRect.Min.Y >= int(viewerScale(v.hwnd, 36)) {
		return false
	}
	if ok, _, _ := viewerClientToScreen.Call(v.hwnd, uintptr(unsafe.Pointer(&point))); ok == 0 {
		return false
	}
	v.releaseInputs()
	packed := uintptr(uint16(point.x)) | uintptr(uint16(point.y))<<16
	viewerDefWindowProc.Call(v.hwnd, viewerWmNCLeftDown, viewerHTCaption, packed)
	return true
}

func viewerMessagePoint(lParam uintptr) viewerPoint {
	return viewerPoint{int32(int16(lParam)), int32(int16(lParam >> 16))}
}

func (v *nativeViewer) emit(ev ViewerEvent) {
	if v.options.Input != nil {
		v.options.Input(ev)
	}
}

func (v *nativeViewer) frameTag() uint64 {
	if v.displayed != nil {
		return v.displayed.tag
	}
	if first := v.latest.Load(); first != nil {
		return first.tag
	}
	return 0
}

func (v *nativeViewer) pointer(kind ViewerEventKind, pt viewerPoint, button, delta int, down bool) {
	frame, area := v.displayed, v.imageRect
	if frame == nil || area.Empty() {
		return
	}
	x, y := int(pt.x), int(pt.y)
	inside := image.Pt(x, y).In(area)
	anyButton := v.holdingButton()
	if !inside && !(kind == ViewerMouseMove && anyButton) &&
		!(kind == ViewerMouseButton && !down && v.buttons[button]) {
		return
	}
	ev := ViewerEvent{
		Kind: kind, FrameTag: frame.tag, Width: frame.width, Height: frame.height,
		X:      max(0, min(x-area.Min.X, area.Dx()-1)) * frame.width / area.Dx(),
		Y:      max(0, min(y-area.Min.Y, area.Dy()-1)) * frame.height / area.Dy(),
		Button: button, Delta: delta, Down: down,
	}
	if kind == ViewerMouseButton {
		if !down && !v.buttons[button] {
			return
		}
		v.buttons[button] = down
		if down && !anyButton {
			viewerSetCapture.Call(v.hwnd)
		}
	}
	v.lastMouse = ev
	v.emit(ev)
	if kind == ViewerMouseButton && !down {
		v.releaseCaptureIfIdle()
	}
}

func (v *nativeViewer) key(key uint32, down bool) {
	if down {
		v.keys[key] = true
	} else {
		if !v.keys[key] {
			return
		}
		delete(v.keys, key)
	}
	v.emit(ViewerEvent{Kind: ViewerKey, FrameTag: v.frameTag(), VirtualKey: key, Down: down})
}

func (v *nativeViewer) releaseButtons() {
	for button, down := range v.buttons {
		if down {
			v.buttons[button] = false
			ev := v.lastMouse
			ev.Kind, ev.Button, ev.Down, ev.Delta = ViewerMouseButton, button, false, 0
			v.emit(ev)
		}
	}
}

func (v *nativeViewer) releaseCaptureIfIdle() {
	if !v.holdingButton() {
		if hwnd, _, _ := viewerGetCapture.Call(); hwnd == v.hwnd {
			viewerReleaseCapture.Call()
		}
	}
}

func (v *nativeViewer) holdingButton() bool {
	return v.buttons[0] || v.buttons[1] || v.buttons[2]
}

func (v *nativeViewer) releaseInputs() {
	v.releaseButtons()
	v.releaseCaptureIfIdle()
	for key := range v.keys {
		v.key(key, false)
	}
}
