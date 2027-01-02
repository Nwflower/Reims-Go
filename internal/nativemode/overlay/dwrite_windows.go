//go:build windows

package overlay

import (
	"math"
	"syscall"
	"unsafe"
)

type comGUID struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

type comObj struct {
	vtbl *[80]uintptr
}

func (o *comObj) release() {
	if o != nil {
		_, _, _ = syscall.SyscallN(o.vtbl[2], uintptr(unsafe.Pointer(o)))
	}
}

const (
	slotD2DFactoryCreateDCRT  = 16
	slotD2DRTCreateSolidBrush = 8
	slotD2DRTFillRect         = 17
	slotD2DRTDrawTextLayout   = 28
	slotD2DRTSetTextAAMode    = 34
	slotD2DRTBeginDraw        = 48
	slotD2DRTEndDraw          = 49
	slotD2DDCRTBindDC         = 57
	slotD2DBrushSetColor      = 8
	slotDWFactoryCreateFormat = 15
	slotDWFactoryCreateLayout = 18
	slotDWLayoutSetTextAlign  = 3
	slotDWLayoutSetParaAlign  = 4
)

var (
	d2d1OvlDLL     = syscall.NewLazyDLL("d2d1.dll")
	dwriteOvlDLL   = syscall.NewLazyDLL("dwrite.dll")
	procD2D1Create = d2d1OvlDLL.NewProc("D2D1CreateFactory")
	procDWCreate   = dwriteOvlDLL.NewProc("DWriteCreateFactory")
	iidD2D1Factory = comGUID{0x06152247, 0x6f50, 0x465a, [8]byte{0x92, 0x45, 0x11, 0x8b, 0xfd, 0x3b, 0x60, 0x07}}
	iidDWFactory   = comGUID{0xb859ee5a, 0xd838, 0x4b5b, [8]byte{0xa2, 0xe8, 0x1a, 0xdc, 0x7d, 0x93, 0xdb, 0x48}}
)

type d2dPixelFmt struct {
	format    uint32
	alphaMode uint32
}

type d2dRTProps struct {
	typ        uint32
	pixelFmt   d2dPixelFmt
	dpiX, dpiY float32
	usage      uint32
	minLevel   uint32
}

type d2dColorF struct {
	r, g, b, a float32
}

type d2dRectF struct {
	left, top, right, bottom float32
}

// swDWriteRenderer owns per-UI-thread software Direct2D + DirectWrite COM
// resources (zero GPU/VRAM contention) with automatic D2DERR_RECREATE_TARGET
// recovery on GPU TDR and full release when overlay enters ModeHidden.
type swDWriteRenderer struct {
	d2dFac   *comObj
	dwFac    *comObj
	dcRT     *comObj
	brush    *comObj
	titleFmt *comObj
	bodyFmt  *comObj
	failed   bool
}

func (r *swDWriteRenderer) releaseTarget() {
	r.brush.release()
	r.brush = nil
	r.dcRT.release()
	r.dcRT = nil
}

func (r *swDWriteRenderer) releaseAll() {
	r.releaseTarget()
	r.titleFmt.release()
	r.titleFmt = nil
	r.bodyFmt.release()
	r.bodyFmt = nil
	r.dwFac.release()
	r.dwFac = nil
	r.d2dFac.release()
	r.d2dFac = nil
}

func (r *swDWriteRenderer) ensureReady() bool {
	if r.failed {
		return false
	}
	if r.d2dFac == nil || r.dwFac == nil {
		if procD2D1Create.Find() != nil || procDWCreate.Find() != nil {
			r.failed = true
			return false
		}
		var d2dFac *comObj
		hr, _, _ := procD2D1Create.Call(0, uintptr(unsafe.Pointer(&iidD2D1Factory)), 0, uintptr(unsafe.Pointer(&d2dFac)))
		if int32(hr) < 0 || d2dFac == nil {
			r.failed = true
			return false
		}
		var dwFac *comObj
		hr, _, _ = procDWCreate.Call(0, uintptr(unsafe.Pointer(&iidDWFactory)), uintptr(unsafe.Pointer(&dwFac)))
		if int32(hr) < 0 || dwFac == nil {
			d2dFac.release()
			r.failed = true
			return false
		}
		r.d2dFac = d2dFac
		r.dwFac = dwFac
		r.titleFmt = r.createTextFormat("Microsoft YaHei UI", 600, 20.0)
		r.bodyFmt = r.createTextFormat("Microsoft YaHei UI", 400, 14.0)
	}
	if r.dcRT == nil {
		props := d2dRTProps{
			typ:      1,                                     // D2D1_RENDER_TARGET_TYPE_SOFTWARE (CPU WARP, zero VRAM contention)
			pixelFmt: d2dPixelFmt{format: 87, alphaMode: 3}, // DXGI_FORMAT_B8G8R8A8_UNORM + IGNORE
			dpiX:     96,
			dpiY:     96,
		}
		var rt *comObj
		hr, _, _ := syscall.SyscallN(r.d2dFac.vtbl[slotD2DFactoryCreateDCRT], uintptr(unsafe.Pointer(r.d2dFac)), uintptr(unsafe.Pointer(&props)), uintptr(unsafe.Pointer(&rt)))
		if int32(hr) < 0 || rt == nil {
			return false
		}
		_, _, _ = syscall.SyscallN(rt.vtbl[slotD2DRTSetTextAAMode], uintptr(unsafe.Pointer(rt)), 2) // GRAYSCALE
		white := d2dColorF{1, 1, 1, 1}
		var br *comObj
		hr, _, _ = syscall.SyscallN(rt.vtbl[slotD2DRTCreateSolidBrush], uintptr(unsafe.Pointer(rt)), uintptr(unsafe.Pointer(&white)), 0, uintptr(unsafe.Pointer(&br)))
		if int32(hr) < 0 || br == nil {
			rt.release()
			return false
		}
		r.dcRT = rt
		r.brush = br
	}
	return r.titleFmt != nil && r.bodyFmt != nil
}

func (r *swDWriteRenderer) createTextFormat(family string, weight uint32, size float32) *comObj {
	famPtr, err := syscall.UTF16PtrFromString(family)
	if err != nil {
		return nil
	}
	locPtr, _ := syscall.UTF16PtrFromString("zh-CN")
	var fmtObj *comObj
	hr, _, _ := syscall.SyscallN(
		r.dwFac.vtbl[slotDWFactoryCreateFormat],
		uintptr(unsafe.Pointer(r.dwFac)),
		uintptr(unsafe.Pointer(famPtr)),
		0,
		uintptr(weight),
		0, // DWRITE_FONT_STYLE_NORMAL
		5, // DWRITE_FONT_STRETCH_NORMAL
		uintptr(math.Float32bits(size)),
		uintptr(unsafe.Pointer(locPtr)),
		uintptr(unsafe.Pointer(&fmtObj)),
	)
	if int32(hr) < 0 {
		return nil
	}
	return fmtObj
}

func packPoint2F(x, y float32) uintptr {
	return uintptr(uint64(math.Float32bits(x)) | uint64(math.Float32bits(y))<<32)
}

func (r *swDWriteRenderer) paint(hdc uintptr, rc ovlRect, st CardState) bool {
	if !r.ensureReady() {
		return false
	}
	hr, _, _ := syscall.SyscallN(r.dcRT.vtbl[slotD2DDCRTBindDC], uintptr(unsafe.Pointer(r.dcRT)), hdc, uintptr(unsafe.Pointer(&rc)))
	if int32(hr) < 0 {
		if int32(hr) == d2dErrRecreateTgt {
			r.releaseTarget()
		}
		return false
	}
	_, _, _ = syscall.SyscallN(r.dcRT.vtbl[slotD2DRTBeginDraw], uintptr(unsafe.Pointer(r.dcRT)))

	fill := func(box ovlRect, col d2dColorF) {
		_, _, _ = syscall.SyscallN(r.brush.vtbl[slotD2DBrushSetColor], uintptr(unsafe.Pointer(r.brush)), uintptr(unsafe.Pointer(&col)))
		rf := d2dRectF{float32(box.Left), float32(box.Top), float32(box.Right), float32(box.Bottom)}
		_, _, _ = syscall.SyscallN(r.dcRT.vtbl[slotD2DRTFillRect], uintptr(unsafe.Pointer(r.dcRT)), uintptr(unsafe.Pointer(&rf)), uintptr(unsafe.Pointer(r.brush)))
	}
	drawText := func(text string, tf *comObj, box ovlRect, col d2dColorF, center bool) {
		if text == "" || tf == nil {
			return
		}
		u16, err := syscall.UTF16FromString(text)
		if err != nil || len(u16) <= 1 {
			return
		}
		w := float32(box.Right - box.Left)
		h := float32(box.Bottom - box.Top)
		var layout *comObj
		hr, _, _ := syscall.SyscallN(
			r.dwFac.vtbl[slotDWFactoryCreateLayout],
			uintptr(unsafe.Pointer(r.dwFac)),
			uintptr(unsafe.Pointer(&u16[0])),
			uintptr(len(u16)-1),
			uintptr(unsafe.Pointer(tf)),
			uintptr(math.Float32bits(w)),
			uintptr(math.Float32bits(h)),
			uintptr(unsafe.Pointer(&layout)),
		)
		if int32(hr) < 0 || layout == nil {
			return
		}
		defer layout.release()
		if center {
			_, _, _ = syscall.SyscallN(layout.vtbl[slotDWLayoutSetTextAlign], uintptr(unsafe.Pointer(layout)), 2)
			_, _, _ = syscall.SyscallN(layout.vtbl[slotDWLayoutSetParaAlign], uintptr(unsafe.Pointer(layout)), 2)
		}
		_, _, _ = syscall.SyscallN(r.brush.vtbl[slotD2DBrushSetColor], uintptr(unsafe.Pointer(r.brush)), uintptr(unsafe.Pointer(&col)))
		_, _, _ = syscall.SyscallN(r.dcRT.vtbl[slotD2DRTDrawTextLayout], uintptr(unsafe.Pointer(r.dcRT)), packPoint2F(float32(box.Left), float32(box.Top)), uintptr(unsafe.Pointer(layout)), uintptr(unsafe.Pointer(r.brush)), 0)
	}

	fill(rc, d2dColorF{0.08, 0.09, 0.11, 1})
	drawText(st.Title, r.titleFmt, ovlRect{Left: 28, Top: 24, Right: rc.Right - 28, Bottom: 66}, d2dColorF{0.97, 0.98, 0.99, 1}, false)
	drawText(st.Detail, r.bodyFmt, ovlRect{Left: 28, Top: 72, Right: rc.Right - 28, Bottom: 132}, d2dColorF{0.78, 0.81, 0.86, 1}, false)

	if st.Mode == ModeProgress {
		track := ovlRect{Left: 28, Top: 164, Right: rc.Right - 28, Bottom: 180}
		fill(track, d2dColorF{0.18, 0.20, 0.24, 1})
		fillW := (track.Right - track.Left) * int32(st.ProgressPct) / 100
		if fillW > 0 {
			fill(ovlRect{Left: track.Left, Top: track.Top, Right: track.Left + fillW, Bottom: track.Bottom}, d2dColorF{0.23, 0.51, 0.96, 1})
		}
	} else {
		if st.SuspendNotice != "" {
			drawText(st.SuspendNotice, r.bodyFmt, ovlRect{Left: 28, Top: 138, Right: rc.Right - 28, Bottom: 182}, d2dColorF{0.93, 0.72, 0.34, 1}, false)
		}
		rects := buttonRectsForCard(rc, len(st.Buttons))
		for i, btn := range st.Buttons {
			col := d2dColorF{0.17, 0.19, 0.23, 1}
			if !btn.Enabled {
				col = d2dColorF{0.12, 0.13, 0.16, 1}
			} else if i == st.FocusIndex {
				col = d2dColorF{0.20, 0.45, 0.86, 1}
				if btn.Danger {
					col = d2dColorF{0.78, 0.21, 0.21, 1}
				}
			}
			fill(rects[i], col)
			txtCol := d2dColorF{0.98, 0.98, 0.99, 1}
			if !btn.Enabled {
				txtCol = d2dColorF{0.48, 0.50, 0.54, 1}
			}
			drawText(btn.Label, r.bodyFmt, rects[i], txtCol, true)
		}
	}

	var tag1, tag2 uint64
	endHR, _, _ := syscall.SyscallN(r.dcRT.vtbl[slotD2DRTEndDraw], uintptr(unsafe.Pointer(r.dcRT)), uintptr(unsafe.Pointer(&tag1)), uintptr(unsafe.Pointer(&tag2)))
	if int32(endHR) == d2dErrRecreateTgt {
		// Recreate software Direct2D target cleanly after GPU TDR.
		r.releaseTarget()
		return false
	}
	return int32(endHR) >= 0
}
