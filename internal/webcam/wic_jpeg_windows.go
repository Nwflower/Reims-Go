//go:build windows

package webcam

import (
	"errors"
	"fmt"
	"math"
	"syscall"
	"unsafe"
)

var (
	clsidWICImagingFactory     = guid{0xcacaf262, 0x9370, 0x4615, [8]byte{0xa1, 0x3b, 0x9f, 0x55, 0x39, 0xda, 0x4c, 0x0a}}
	iidIWICImagingFactory      = guid{0xec5ec8a9, 0xc395, 0x4314, [8]byte{0x9c, 0x77, 0x54, 0xd7, 0xa9, 0x35, 0xff, 0x70}}
	guidContainerFormatJpeg    = guid{0x19e4a5aa, 0x5662, 0x4fc5, [8]byte{0xa0, 0xc0, 0x17, 0x58, 0x02, 0x8e, 0x10, 0x57}}
	guidWICPixelFormat32bppBGR = guid{0x6fddc324, 0x4e03, 0x4bfe, [8]byte{0xb1, 0x85, 0x3d, 0x77, 0x76, 0x8d, 0xc9, 0x0e}}
)

const (
	clsctxInprocServer      = 0x1
	wicBitmapEncoderNoCache = 0x2
	streamSeekCur           = 0x1
	propBag2TypeData        = 0x1
	vtR4                    = 0x4
)

// propBag2 matches 64-bit Windows PROPBAG2 (40 bytes).
type propBag2 struct {
	dwType   uint32
	vt       uint16
	cfType   uint16
	dwHint   uint32
	_pad     uint32
	pstrName *uint16
	clsid    guid
}

// winVariant matches 64-bit Windows VARIANT (24 bytes).
type winVariant struct {
	vt   uint16
	r1   uint16
	r2   uint16
	r3   uint16
	val  uint64
	_pad uint64
}

// WICJPEGEncoder encodes 32bppBGR frames to JPEG via Windows Imaging Component.
// Callers must initialize COM on the OS thread that creates and uses the encoder.
type WICJPEGEncoder struct {
	factory     *comObj
	quality     float32
	qualityName *uint16
	flipBuf     []byte
}

// NewWICJPEGEncoder creates a WIC imaging factory bound to the current COM thread.
func NewWICJPEGEncoder(quality float32) (*WICJPEGEncoder, error) {
	if quality <= 0 {
		quality = 0.55
	}
	if quality < 0.1 {
		quality = 0.1
	}
	if quality > 1.0 {
		quality = 1.0
	}
	namePtr, err := syscall.UTF16PtrFromString("ImageQuality")
	if err != nil {
		return nil, err
	}
	var factory *comObj
	hr, _, _ := procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidWICImagingFactory)),
		0,
		clsctxInprocServer,
		uintptr(unsafe.Pointer(&iidIWICImagingFactory)),
		uintptr(unsafe.Pointer(&factory)),
	)
	if err := checkHR("CoCreateInstance(CLSID_WICImagingFactory)", hr); err != nil {
		return nil, err
	}
	return &WICJPEGEncoder{factory: factory, quality: quality, qualityName: namePtr}, nil
}

// Close releases the underlying IWICImagingFactory.
func (e *WICJPEGEncoder) Close() {
	if e == nil || e.factory == nil {
		return
	}
	comRelease(e.factory)
	e.factory = nil
}

// EncodeBGR32 encodes a width*height 32bppBGR pixel buffer into JPEG bytes.
// Positive stride is top-down; negative stride is bottom-up and flipped into
// a reusable buffer so the resulting JPEG is always upright.
func (e *WICJPEGEncoder) EncodeBGR32(pixels []byte, w, h int, stride int32) ([]byte, error) {
	if e == nil || e.factory == nil {
		return nil, errors.New("wic encoder is closed")
	}
	if w <= 0 || h <= 0 {
		return nil, fmt.Errorf("wic: invalid frame size %dx%d", w, h)
	}
	if stride == 0 {
		stride = int32(w * 4)
	}
	absStride := int(stride)
	flip := false
	if absStride < 0 {
		absStride = -absStride
		flip = true
	}
	if absStride < w*4 {
		return nil, fmt.Errorf("wic: stride %d smaller than row width %d", stride, w*4)
	}
	totalBytes := h * absStride
	if len(pixels) < totalBytes {
		return nil, fmt.Errorf("wic: pixel buffer too small: got %d need %d", len(pixels), totalBytes)
	}

	src := pixels[:totalBytes]
	if flip {
		if cap(e.flipBuf) < totalBytes {
			e.flipBuf = make([]byte, totalBytes)
		}
		dst := e.flipBuf[:totalBytes]
		for y := range h {
			srcOff := (h - 1 - y) * absStride
			dstOff := y * absStride
			copy(dst[dstOff:dstOff+absStride], src[srcOff:srcOff+absStride])
		}
		src = dst
	}

	var stream *comObj
	hr, _, _ := procCreateStreamHGlob.Call(0, 1, uintptr(unsafe.Pointer(&stream)))
	if err := checkHR("CreateStreamOnHGlobal", hr); err != nil {
		return nil, err
	}
	defer comRelease(stream)

	var encoder *comObj
	hr = comCall(e.factory, 8, uintptr(unsafe.Pointer(&guidContainerFormatJpeg)), 0, uintptr(unsafe.Pointer(&encoder)))
	if err := checkHR("IWICImagingFactory::CreateEncoder", hr); err != nil {
		return nil, err
	}
	defer comRelease(encoder)

	hr = comCall(encoder, 3, uintptr(unsafe.Pointer(stream)), wicBitmapEncoderNoCache)
	if err := checkHR("IWICBitmapEncoder::Initialize", hr); err != nil {
		return nil, err
	}

	var frame, propBag *comObj
	hr = comCall(encoder, 10, uintptr(unsafe.Pointer(&frame)), uintptr(unsafe.Pointer(&propBag)))
	if err := checkHR("IWICBitmapEncoder::CreateNewFrame", hr); err != nil {
		return nil, err
	}
	defer comRelease(frame)
	defer comRelease(propBag)

	if propBag != nil {
		opt := propBag2{dwType: propBag2TypeData, vt: vtR4, pstrName: e.qualityName}
		val := winVariant{vt: vtR4, val: uint64(math.Float32bits(e.quality))}
		hr = comCall(propBag, 4, 1, uintptr(unsafe.Pointer(&opt)), uintptr(unsafe.Pointer(&val)))
		if err := checkHR("IPropertyBag2::Write(ImageQuality)", hr); err != nil {
			return nil, err
		}
	}

	hr = comCall(frame, 3, uintptr(unsafe.Pointer(propBag)))
	if err := checkHR("IWICBitmapFrameEncode::Initialize", hr); err != nil {
		return nil, err
	}
	hr = comCall(frame, 4, uintptr(uint32(w)), uintptr(uint32(h)))
	if err := checkHR("IWICBitmapFrameEncode::SetSize", hr); err != nil {
		return nil, err
	}

	pixFmt := guidWICPixelFormat32bppBGR
	hr = comCall(frame, 6, uintptr(unsafe.Pointer(&pixFmt)))
	if err := checkHR("IWICBitmapFrameEncode::SetPixelFormat", hr); err != nil {
		return nil, err
	}

	if err := e.writeFramePixels(frame, src, w, h, absStride, totalBytes, &pixFmt); err != nil {
		return nil, err
	}
	if err := checkHR("IWICBitmapFrameEncode::Commit", comCall(frame, 12)); err != nil {
		return nil, err
	}
	if err := checkHR("IWICBitmapEncoder::Commit", comCall(encoder, 11)); err != nil {
		return nil, err
	}

	var written uint64
	hr = comCall(stream, 5, 0, streamSeekCur, uintptr(unsafe.Pointer(&written)))
	if err := checkHR("IStream::Seek", hr); err != nil {
		return nil, err
	}
	if written == 0 {
		return nil, errors.New("wic: encoded JPEG stream is empty")
	}

	var hGlobal uintptr
	hr, _, _ = procGetHGlobalStream.Call(uintptr(unsafe.Pointer(stream)), uintptr(unsafe.Pointer(&hGlobal)))
	if err := checkHR("GetHGlobalFromStream", hr); err != nil {
		return nil, err
	}
	ptr, _, _ := procGlobalLock.Call(hGlobal)
	if ptr == 0 {
		return nil, errors.New("wic: GlobalLock returned nil")
	}
	defer procGlobalUnlock.Call(hGlobal)

	out := make([]byte, int(written))
	_, _, _ = procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&out[0])), ptr, uintptr(written))
	return out, nil
}

func (e *WICJPEGEncoder) writeFramePixels(frame *comObj, src []byte, w, h, absStride, totalBytes int, pixFmt *guid) error {
	if *pixFmt == guidWICPixelFormat32bppBGR {
		hr := comCall(frame, 10, uintptr(uint32(h)), uintptr(uint32(absStride)), uintptr(uint32(totalBytes)), uintptr(unsafe.Pointer(&src[0])))
		return checkHR("IWICBitmapFrameEncode::WritePixels", hr)
	}
	var bitmap *comObj
	hr := comCall(e.factory, 20, uintptr(uint32(w)), uintptr(uint32(h)),
		uintptr(unsafe.Pointer(&guidWICPixelFormat32bppBGR)),
		uintptr(uint32(absStride)), uintptr(uint32(totalBytes)),
		uintptr(unsafe.Pointer(&src[0])), uintptr(unsafe.Pointer(&bitmap)))
	if err := checkHR("IWICImagingFactory::CreateBitmapFromMemory", hr); err != nil {
		return err
	}
	defer comRelease(bitmap)

	var converter *comObj
	hr = comCall(e.factory, 10, uintptr(unsafe.Pointer(&converter)))
	if err := checkHR("IWICImagingFactory::CreateFormatConverter", hr); err != nil {
		return err
	}
	defer comRelease(converter)

	hr = comCall(converter, 8, uintptr(unsafe.Pointer(bitmap)), uintptr(unsafe.Pointer(pixFmt)), 0, 0, 0, 0)
	if err := checkHR("IWICFormatConverter::Initialize", hr); err != nil {
		return err
	}
	hr = comCall(frame, 11, uintptr(unsafe.Pointer(converter)), 0)
	return checkHR("IWICBitmapFrameEncode::WriteSource", hr)
}
