//go:build windows

package appwindow

import (
	"image"
	"unsafe"
)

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
