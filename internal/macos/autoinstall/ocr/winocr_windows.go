//go:build windows

package ocr

import (
	"context"
	"errors"
	"fmt"
	"image"
	"math"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	roInitMultithreaded = 1
	sOK                 = 0
	sFalse              = 1
	rpcEChangedMode     = 0x80010106

	bitmapPixelFormatBgra8       = 87
	bitmapAlphaModePremul        = 0
	asyncStatusStarted           = 0
	asyncStatusCompleted         = 1
	asyncStatusCanceled          = 2
	asyncStatusError             = 3
	defaultWinOCRMaxDimension    = 2600
	defaultWinOCRRecognizeBudget = 30 * time.Second
)

var (
	combase                       = windows.NewLazySystemDLL("combase.dll")
	ntdll                         = windows.NewLazySystemDLL("ntdll.dll")
	procRoInitialize              = combase.NewProc("RoInitialize")
	procRoGetActivationFactory    = combase.NewProc("RoGetActivationFactory")
	procWindowsCreateString       = combase.NewProc("WindowsCreateString")
	procWindowsDeleteString       = combase.NewProc("WindowsDeleteString")
	procWindowsGetStringRawBuffer = combase.NewProc("WindowsGetStringRawBuffer")
	procRtlMoveMemory             = ntdll.NewProc("RtlMoveMemory")

	iidLanguageFactory      = windows.GUID{Data1: 0x9B0252AC, Data2: 0x0C27, Data3: 0x44F8, Data4: [8]byte{0xB7, 0x92, 0x97, 0x93, 0xFB, 0x66, 0xC6, 0x3E}}
	iidOcrEngineStatics     = windows.GUID{Data1: 0x5BFFA85A, Data2: 0x3384, Data3: 0x3540, Data4: [8]byte{0x99, 0x40, 0x69, 0x91, 0x20, 0xD4, 0x28, 0xA8}}
	iidBufferFactory        = windows.GUID{Data1: 0x71AF914D, Data2: 0xC10F, Data3: 0x484B, Data4: [8]byte{0xBC, 0x50, 0x14, 0xBC, 0x62, 0x3B, 0x3A, 0x27}}
	iidBufferByteAccess     = windows.GUID{Data1: 0x905A0FEF, Data2: 0xBC53, Data3: 0x11DF, Data4: [8]byte{0x8C, 0x49, 0x00, 0x1E, 0x4F, 0xC6, 0x86, 0xDA}}
	iidSoftwareBitmapStatic = windows.GUID{Data1: 0xDF0385DB, Data2: 0x672F, Data3: 0x4A9D, Data4: [8]byte{0x80, 0x6E, 0xC2, 0x44, 0x2F, 0x34, 0x3E, 0x86}}
	iidAsyncInfo            = windows.GUID{Data1: 0x00000036, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidClosable             = windows.GUID{Data1: 0x30D5A829, Data2: 0x7FA4, Data3: 0x4026, Data4: [8]byte{0x83, 0xBB, 0xD7, 0x5B, 0xAE, 0x4E, 0xA9, 0x9E}}
)

type winRectF struct {
	X, Y, Width, Height float32
}

func vtableEntry(obj uintptr, slot uintptr) uintptr {
	var vtbl uintptr
	_, _, _ = procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&vtbl)), obj, unsafe.Sizeof(vtbl))
	var fn uintptr
	_, _, _ = procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&fn)), vtbl+slot*unsafe.Sizeof(uintptr(0)), unsafe.Sizeof(fn))
	return fn
}

func comRelease(obj uintptr) {
	if obj == 0 {
		return
	}
	_, _, _ = syscall.SyscallN(vtableEntry(obj, 2), obj)
}

func comQueryInterface(obj uintptr, iid *windows.GUID) (uintptr, error) {
	if obj == 0 {
		return 0, errors.New("nil COM object")
	}
	var out uintptr
	hr, _, _ := syscall.SyscallN(vtableEntry(obj, 0), obj, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&out)))
	if uint32(hr) != sOK || out == 0 {
		return 0, fmt.Errorf("QueryInterface failed: 0x%08x", uint32(hr))
	}
	return out, nil
}

func comCloseIfClosable(obj uintptr) {
	if obj == 0 {
		return
	}
	closable, err := comQueryInterface(obj, &iidClosable)
	if err != nil {
		return
	}
	defer comRelease(closable)
	_, _, _ = syscall.SyscallN(vtableEntry(closable, 6), closable)
}

func ensureRoInit() error {
	hr, _, _ := procRoInitialize.Call(roInitMultithreaded)
	code := uint32(hr)
	if code == sOK || code == sFalse || code == rpcEChangedMode {
		return nil
	}
	return fmt.Errorf("RoInitialize failed: 0x%08x", code)
}

func newHString(s string) (uintptr, error) {
	u16, err := windows.UTF16FromString(s)
	if err != nil {
		return 0, err
	}
	length := uint32(len(u16) - 1)
	var hs uintptr
	var ptr uintptr
	if length > 0 {
		ptr = uintptr(unsafe.Pointer(&u16[0]))
	}
	hr, _, _ := procWindowsCreateString.Call(ptr, uintptr(length), uintptr(unsafe.Pointer(&hs)))
	if uint32(hr) != sOK {
		return 0, fmt.Errorf("WindowsCreateString(%q) failed: 0x%08x", s, uint32(hr))
	}
	return hs, nil
}

func deleteHString(hs uintptr) {
	if hs != 0 {
		_, _, _ = procWindowsDeleteString.Call(hs)
	}
}

func hstringToGo(hs uintptr) string {
	if hs == 0 {
		return ""
	}
	var length uint32
	raw, _, _ := procWindowsGetStringRawBuffer.Call(hs, uintptr(unsafe.Pointer(&length)))
	if raw == 0 || length == 0 {
		return ""
	}
	buf := make([]uint16, length)
	_, _, _ = procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&buf[0])), raw, uintptr(length)*2)
	return windows.UTF16ToString(buf)
}

func activationFactory(className string, iid *windows.GUID) (uintptr, error) {
	hs, err := newHString(className)
	if err != nil {
		return 0, err
	}
	defer deleteHString(hs)
	var factory uintptr
	hr, _, _ := procRoGetActivationFactory.Call(hs, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&factory)))
	if uint32(hr) != sOK || factory == 0 {
		return 0, fmt.Errorf("RoGetActivationFactory(%s) failed: 0x%08x", className, uint32(hr))
	}
	return factory, nil
}

// ListWinOCRLanguages queries Windows.Media.Ocr.OcrEngine for installed
// recognizer language tags and the OS-reported MaxImageDimension.
func ListWinOCRLanguages() ([]string, int, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if err := ensureRoInit(); err != nil {
		return nil, defaultWinOCRMaxDimension, err
	}
	statics, err := activationFactory("Windows.Media.Ocr.OcrEngine", &iidOcrEngineStatics)
	if err != nil {
		return nil, defaultWinOCRMaxDimension, err
	}
	defer comRelease(statics)

	// IOcrEngineStatics::get_MaxImageDimension (slot 6)
	var maxDim uint32
	hr, _, _ := syscall.SyscallN(vtableEntry(statics, 6), statics, uintptr(unsafe.Pointer(&maxDim)))
	if uint32(hr) != sOK || maxDim == 0 {
		maxDim = defaultWinOCRMaxDimension
	}

	// IOcrEngineStatics::get_AvailableRecognizerLanguages (slot 7)
	var vec uintptr
	hr, _, _ = syscall.SyscallN(vtableEntry(statics, 7), statics, uintptr(unsafe.Pointer(&vec)))
	if uint32(hr) != sOK || vec == 0 {
		return nil, int(maxDim), fmt.Errorf("get_AvailableRecognizerLanguages failed: 0x%08x", uint32(hr))
	}
	defer comRelease(vec)

	// IVectorView<Language>::get_Size (slot 7)
	var count uint32
	hr, _, _ = syscall.SyscallN(vtableEntry(vec, 7), vec, uintptr(unsafe.Pointer(&count)))
	if uint32(hr) != sOK {
		return nil, int(maxDim), fmt.Errorf("IVectorView::get_Size failed: 0x%08x", uint32(hr))
	}

	langs := make([]string, 0, count)
	for i := uint32(0); i < count; i++ {
		var langObj uintptr
		hr, _, _ = syscall.SyscallN(vtableEntry(vec, 6), vec, uintptr(i), uintptr(unsafe.Pointer(&langObj)))
		if uint32(hr) != sOK || langObj == 0 {
			continue
		}
		var tagHS uintptr
		hr, _, _ = syscall.SyscallN(vtableEntry(langObj, 6), langObj, uintptr(unsafe.Pointer(&tagHS)))
		if uint32(hr) == sOK && tagHS != 0 {
			if tag := strings.TrimSpace(hstringToGo(tagHS)); tag != "" {
				langs = append(langs, tag)
			}
			deleteHString(tagHS)
		}
		comRelease(langObj)
	}
	return langs, int(maxDim), nil
}

// WinOCREngine invokes the official public WinRT API Windows.Media.Ocr directly
// via combase.dll COM vtables (CGO_ENABLED=0, zero PowerShell subprocesses).
type WinOCREngine struct {
	mu          sync.Mutex
	closed      bool
	closing     atomic.Bool
	closeOnce   sync.Once
	closeCh     chan struct{}
	languageTag string
	maxDim      int
	engine      uintptr // IOcrEngine*
	bufFactory  uintptr // IBufferFactory*
	bmpStatics  uintptr // ISoftwareBitmapStatics*
}

// NewWinOCREngine creates an OcrEngine bound to languageTag (or user profile
// languages when languageTag is empty).
func NewWinOCREngine(languageTag string) (*WinOCREngine, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if err := ensureRoInit(); err != nil {
		return nil, err
	}
	statics, err := activationFactory("Windows.Media.Ocr.OcrEngine", &iidOcrEngineStatics)
	if err != nil {
		return nil, err
	}
	defer comRelease(statics)

	var maxDim uint32
	hr, _, _ := syscall.SyscallN(vtableEntry(statics, 6), statics, uintptr(unsafe.Pointer(&maxDim)))
	if uint32(hr) != sOK || maxDim == 0 {
		maxDim = defaultWinOCRMaxDimension
	}

	var engine uintptr
	if tag := strings.TrimSpace(languageTag); tag != "" {
		langFactory, err := activationFactory("Windows.Globalization.Language", &iidLanguageFactory)
		if err != nil {
			return nil, err
		}
		defer comRelease(langFactory)

		tagHS, err := newHString(tag)
		if err != nil {
			return nil, err
		}
		defer deleteHString(tagHS)

		var langObj uintptr
		hr, _, _ = syscall.SyscallN(vtableEntry(langFactory, 6), langFactory, tagHS, uintptr(unsafe.Pointer(&langObj)))
		if uint32(hr) != sOK || langObj == 0 {
			return nil, fmt.Errorf("CreateLanguage(%q) failed: 0x%08x", tag, uint32(hr))
		}
		defer comRelease(langObj)

		// IOcrEngineStatics::TryCreateFromLanguage (slot 9)
		hr, _, _ = syscall.SyscallN(vtableEntry(statics, 9), statics, langObj, uintptr(unsafe.Pointer(&engine)))
		if uint32(hr) != sOK || engine == 0 {
			return nil, fmt.Errorf("OcrEngine.TryCreateFromLanguage(%q) returned nil (0x%08x)", tag, uint32(hr))
		}
	} else {
		// IOcrEngineStatics::TryCreateFromUserProfileLanguages (slot 10)
		hr, _, _ = syscall.SyscallN(vtableEntry(statics, 10), statics, uintptr(unsafe.Pointer(&engine)))
		if uint32(hr) != sOK || engine == 0 {
			return nil, fmt.Errorf("OcrEngine.TryCreateFromUserProfileLanguages returned nil (0x%08x)", uint32(hr))
		}
	}

	bufFactory, err := activationFactory("Windows.Storage.Streams.Buffer", &iidBufferFactory)
	if err != nil {
		comRelease(engine)
		return nil, err
	}
	bmpStatics, err := activationFactory("Windows.Graphics.Imaging.SoftwareBitmap", &iidSoftwareBitmapStatic)
	if err != nil {
		comRelease(bufFactory)
		comRelease(engine)
		return nil, err
	}

	return &WinOCREngine{
		closeCh:     make(chan struct{}),
		languageTag: languageTag,
		maxDim:      int(maxDim),
		engine:      engine,
		bufFactory:  bufFactory,
		bmpStatics:  bmpStatics,
	}, nil
}

func (e *WinOCREngine) Name() string      { return "winocr" }
func (e *WinOCREngine) MaxDimension() int { return e.maxDim }

func (e *WinOCREngine) Close() error {
	// Signal any in-flight Recognize poll loop BEFORE acquiring e.mu so Close
	// cancels the pending IAsyncInfo instead of blocking indefinitely.
	e.closing.Store(true)
	e.closeOnce.Do(func() {
		if e.closeCh != nil {
			close(e.closeCh)
		}
	})
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil
	}
	e.closed = true
	comRelease(e.bmpStatics)
	comRelease(e.bufFactory)
	comRelease(e.engine)
	e.bmpStatics, e.bufFactory, e.engine = 0, 0, 0
	return nil
}

func (e *WinOCREngine) Recognize(ctx context.Context, img image.Image) (Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultWinOCRRecognizeBudget)
		defer cancel()
	}
	if img == nil {
		return Result{}, errors.New("winocr: nil image")
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return Result{}, errors.New("winocr: empty image")
	}
	if e.maxDim > 0 && (w > e.maxDim || h > e.maxDim) {
		return Result{}, fmt.Errorf("winocr: image %dx%d exceeds MaxImageDimension %d (crop ROI first)", w, h, e.maxDim)
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed || e.engine == 0 {
		return Result{}, errors.New("winocr: engine is closed")
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := ensureRoInit(); err != nil {
		return Result{}, err
	}

	// 1. Allocate WinRT Buffer and write BGRA8 pixels directly via IBufferByteAccess.
	byteLen := uint32(w * h * 4)
	var bufObj uintptr
	hr, _, _ := syscall.SyscallN(vtableEntry(e.bufFactory, 6), e.bufFactory, uintptr(byteLen), uintptr(unsafe.Pointer(&bufObj)))
	if uint32(hr) != sOK || bufObj == 0 {
		return Result{}, fmt.Errorf("Buffer.Create(%d) failed: 0x%08x", byteLen, uint32(hr))
	}
	defer comRelease(bufObj)

	// IBuffer::put_Length (slot 8)
	hr, _, _ = syscall.SyscallN(vtableEntry(bufObj, 8), bufObj, uintptr(byteLen))
	if uint32(hr) != sOK {
		return Result{}, fmt.Errorf("IBuffer::put_Length failed: 0x%08x", uint32(hr))
	}

	byteAccess, err := comQueryInterface(bufObj, &iidBufferByteAccess)
	if err != nil {
		return Result{}, err
	}
	defer comRelease(byteAccess)

	var rawPtr uintptr
	// IBufferByteAccess::Buffer (slot 3, inherits directly from IUnknown)
	hr, _, _ = syscall.SyscallN(vtableEntry(byteAccess, 3), byteAccess, uintptr(unsafe.Pointer(&rawPtr)))
	if uint32(hr) != sOK || rawPtr == 0 {
		return Result{}, fmt.Errorf("IBufferByteAccess::Buffer failed: 0x%08x", uint32(hr))
	}
	bgra := make([]byte, byteLen)
	copyImageToBGRA(img, bgra)
	_, _, _ = procRtlMoveMemory.Call(rawPtr, uintptr(unsafe.Pointer(&bgra[0])), uintptr(byteLen))

	// 2. ISoftwareBitmapStatics (Windows.Graphics.Imaging.idl, after IInspectable 0..5):
	//    6=Copy, 7=Convert, 8=ConvertWithAlpha, 9=CreateCopyFromBuffer,
	//    10=CreateCopyWithAlphaFromBuffer (verified by TestWinOCRLiveRecognitionAndLatency).
	var bmpObj uintptr
	hr, _, _ = syscall.SyscallN(
		vtableEntry(e.bmpStatics, 10),
		e.bmpStatics,
		bufObj,
		uintptr(bitmapPixelFormatBgra8),
		uintptr(int32(w)),
		uintptr(int32(h)),
		uintptr(bitmapAlphaModePremul),
		uintptr(unsafe.Pointer(&bmpObj)),
	)
	if uint32(hr) != sOK || bmpObj == 0 {
		return Result{}, fmt.Errorf("SoftwareBitmap.CreateCopyWithAlphaFromBuffer failed: 0x%08x", uint32(hr))
	}
	defer func() {
		comCloseIfClosable(bmpObj)
		comRelease(bmpObj)
	}()

	// 3. IOcrEngine::RecognizeAsync (slot 6)
	var asyncOp uintptr
	hr, _, _ = syscall.SyscallN(vtableEntry(e.engine, 6), e.engine, bmpObj, uintptr(unsafe.Pointer(&asyncOp)))
	if uint32(hr) != sOK || asyncOp == 0 {
		return Result{}, fmt.Errorf("OcrEngine.RecognizeAsync failed: 0x%08x", uint32(hr))
	}
	defer comRelease(asyncOp)

	asyncInfo, err := comQueryInterface(asyncOp, &iidAsyncInfo)
	if err != nil {
		return Result{}, err
	}
	defer func() {
		// IAsyncInfo::Close (slot 10)
		_, _, _ = syscall.SyscallN(vtableEntry(asyncInfo, 10), asyncInfo)
		comRelease(asyncInfo)
	}()

	// Poll IAsyncInfo::get_Status (slot 7) until completion, engine close, or
	// context cancellation, waking immediately on close/cancel instead of busy-sleeping.
	waitStep := time.Millisecond
	pollTimer := time.NewTimer(waitStep)
	defer pollTimer.Stop()
	for {
		var status uint32
		hr, _, _ = syscall.SyscallN(vtableEntry(asyncInfo, 7), asyncInfo, uintptr(unsafe.Pointer(&status)))
		if uint32(hr) != sOK {
			return Result{}, fmt.Errorf("IAsyncInfo::get_Status failed: 0x%08x", uint32(hr))
		}
		if status == asyncStatusCompleted {
			break
		}
		if status == asyncStatusCanceled {
			return Result{}, context.Canceled
		}
		if status == asyncStatusError {
			var errCode uint32
			_, _, _ = syscall.SyscallN(vtableEntry(asyncInfo, 8), asyncInfo, uintptr(unsafe.Pointer(&errCode)))
			return Result{}, fmt.Errorf("RecognizeAsync error: 0x%08x", errCode)
		}
		if e.closing.Load() {
			_, _, _ = syscall.SyscallN(vtableEntry(asyncInfo, 9), asyncInfo)
			return Result{}, errors.New("winocr: engine is closed")
		}
		if err := ctx.Err(); err != nil {
			// IAsyncInfo::Cancel (slot 9)
			_, _, _ = syscall.SyscallN(vtableEntry(asyncInfo, 9), asyncInfo)
			return Result{}, err
		}
		if !pollTimer.Stop() {
			select {
			case <-pollTimer.C:
			default:
			}
		}
		pollTimer.Reset(waitStep)
		if waitStep < 10*time.Millisecond {
			waitStep *= 2
			if waitStep > 10*time.Millisecond {
				waitStep = 10 * time.Millisecond
			}
		}
		select {
		case <-e.closeCh:
			_, _, _ = syscall.SyscallN(vtableEntry(asyncInfo, 9), asyncInfo)
			return Result{}, errors.New("winocr: engine is closed")
		case <-ctx.Done():
			_, _, _ = syscall.SyscallN(vtableEntry(asyncInfo, 9), asyncInfo)
			return Result{}, ctx.Err()
		case <-pollTimer.C:
		}
	}

	// IAsyncOperation<OcrResult>::GetResults (slot 8)
	var ocrRes uintptr
	hr, _, _ = syscall.SyscallN(vtableEntry(asyncOp, 8), asyncOp, uintptr(unsafe.Pointer(&ocrRes)))
	if uint32(hr) != sOK || ocrRes == 0 {
		return Result{}, fmt.Errorf("RecognizeAsync.GetResults failed: 0x%08x", uint32(hr))
	}
	defer comRelease(ocrRes)

	return extractWinOCRResult(ocrRes)
}

func extractWinOCRResult(ocrRes uintptr) (Result, error) {
	out := Result{Backend: "winocr"}

	// IOcrResult (Windows.Media.Ocr.idl, after IInspectable 0..5):
	// 6=get_Lines, 7=get_TextAngle, 8=get_Text (verified by TestWinOCRLiveRecognitionAndLatency).
	var fullHS uintptr
	hr, _, _ := syscall.SyscallN(vtableEntry(ocrRes, 8), ocrRes, uintptr(unsafe.Pointer(&fullHS)))
	if uint32(hr) == sOK && fullHS != 0 {
		out.Text = hstringToGo(fullHS)
		deleteHString(fullHS)
	}

	// IOcrResult::get_Lines (slot 6)
	var linesVec uintptr
	hr, _, _ = syscall.SyscallN(vtableEntry(ocrRes, 6), ocrRes, uintptr(unsafe.Pointer(&linesVec)))
	if uint32(hr) != sOK || linesVec == 0 {
		return out, nil
	}
	defer comRelease(linesVec)

	var lineCount uint32
	hr, _, _ = syscall.SyscallN(vtableEntry(linesVec, 7), linesVec, uintptr(unsafe.Pointer(&lineCount)))
	if uint32(hr) != sOK {
		return out, nil
	}

	out.Lines = make([]Line, 0, lineCount)
	for i := uint32(0); i < lineCount; i++ {
		var lineObj uintptr
		hr, _, _ = syscall.SyscallN(vtableEntry(linesVec, 6), linesVec, uintptr(i), uintptr(unsafe.Pointer(&lineObj)))
		if uint32(hr) != sOK || lineObj == 0 {
			continue
		}
		line := extractWinOCRLine(lineObj)
		comRelease(lineObj)
		if strings.TrimSpace(line.Text) != "" || len(line.Words) > 0 {
			out.Lines = append(out.Lines, line)
		}
	}
	return out, nil
}

func extractWinOCRLine(lineObj uintptr) Line {
	var line Line
	// IOcrLine::get_Text (slot 7)
	var textHS uintptr
	hr, _, _ := syscall.SyscallN(vtableEntry(lineObj, 7), lineObj, uintptr(unsafe.Pointer(&textHS)))
	if uint32(hr) == sOK && textHS != 0 {
		line.Text = hstringToGo(textHS)
		deleteHString(textHS)
	}

	// IOcrLine::get_Words (slot 6)
	var wordsVec uintptr
	hr, _, _ = syscall.SyscallN(vtableEntry(lineObj, 6), lineObj, uintptr(unsafe.Pointer(&wordsVec)))
	if uint32(hr) != sOK || wordsVec == 0 {
		return line
	}
	defer comRelease(wordsVec)

	var wordCount uint32
	hr, _, _ = syscall.SyscallN(vtableEntry(wordsVec, 7), wordsVec, uintptr(unsafe.Pointer(&wordCount)))
	if uint32(hr) != sOK {
		return line
	}

	line.Words = make([]Word, 0, wordCount)
	for j := uint32(0); j < wordCount; j++ {
		var wordObj uintptr
		hr, _, _ = syscall.SyscallN(vtableEntry(wordsVec, 6), wordsVec, uintptr(j), uintptr(unsafe.Pointer(&wordObj)))
		if uint32(hr) != sOK || wordObj == 0 {
			continue
		}
		var rectF winRectF
		// IOcrWord::get_BoundingRect (slot 6)
		_, _, _ = syscall.SyscallN(vtableEntry(wordObj, 6), wordObj, uintptr(unsafe.Pointer(&rectF)))
		// IOcrWord::get_Text (slot 7)
		var wordHS uintptr
		var wtext string
		if hr2, _, _ := syscall.SyscallN(vtableEntry(wordObj, 7), wordObj, uintptr(unsafe.Pointer(&wordHS))); uint32(hr2) == sOK && wordHS != 0 {
			wtext = hstringToGo(wordHS)
			deleteHString(wordHS)
		}
		comRelease(wordObj)

		wr := image.Rect(
			int(math.Floor(float64(rectF.X))),
			int(math.Floor(float64(rectF.Y))),
			int(math.Ceil(float64(rectF.X+rectF.Width))),
			int(math.Ceil(float64(rectF.Y+rectF.Height))),
		)
		line.Words = append(line.Words, Word{Text: wtext, Rect: wr})
		if line.Rect.Empty() {
			line.Rect = wr
		} else {
			line.Rect = line.Rect.Union(wr)
		}
	}
	return line
}

func copyImageToBGRA(img image.Image, dst []byte) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if rgba, ok := img.(*image.RGBA); ok {
		for y := 0; y < h; y++ {
			srow := rgba.Pix[(b.Min.Y+y-rgba.Rect.Min.Y)*rgba.Stride+(b.Min.X-rgba.Rect.Min.X)*4:]
			drow := dst[y*w*4:]
			for x := 0; x < w; x++ {
				off := x * 4
				drow[off+0] = srow[off+2] // B
				drow[off+1] = srow[off+1] // G
				drow[off+2] = srow[off+0] // R
				drow[off+3] = srow[off+3] // A
			}
		}
		return
	}
	for y := 0; y < h; y++ {
		drow := dst[y*w*4:]
		for x := 0; x < w; x++ {
			r, g, bl, a := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
			off := x * 4
			drow[off+0] = uint8(bl >> 8)
			drow[off+1] = uint8(g >> 8)
			drow[off+2] = uint8(r >> 8)
			drow[off+3] = uint8(a >> 8)
		}
	}
}
