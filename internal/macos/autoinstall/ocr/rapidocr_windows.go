//go:build windows

package ocr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// C ABI mirrors RapidAI/RapidOcrOnnx include/OcrLiteCApi.h (Apache-2.0):
//
//	typedef struct { int padding; int maxSideLen; float boxScoreThresh; float boxThresh;
//	                 float unClipRatio; int doAngle; int mostAngle; } OCR_PARAM;
//	typedef struct { uint8_t type; int32_t dataLength; uint8_t* data; int32_t channels; } OCR_INPUT;
//	typedef struct { uint8_t code; uint64_t dbNetTime; uint8_t* strRes; } OCR_RESULT;
type rapidOCRParam struct {
	Padding        int32
	MaxSideLen     int32
	BoxScoreThresh float32
	BoxThresh      float32
	UnClipRatio    float32
	DoAngle        int32
	MostAngle      int32
}

type rapidOCRInput struct {
	Type       uint8
	_          [3]byte
	DataLength int32
	Data       *byte
	Channels   int32
	_          [4]byte
}

type rapidOCRResult struct {
	Code      uint8
	_         [7]byte
	DBNetTime uint64
	StrRes    *byte
}

// RapidOCREngine loads Apache-2.0 RapidOcrOnnx.dll via LoadLibraryEx with
// LOAD_LIBRARY_SEARCH_DLL_LOAD_DIR (CGO_ENABLED=0, never mutating global DLL
// search paths of the host process) and guards all calls with a mutex.
type RapidOCREngine struct {
	mu          sync.Mutex
	closed      bool
	dll         *windows.DLL
	handle      uintptr
	procInit    *windows.Proc
	procDetect  *windows.Proc
	procFree    *windows.Proc
	procDestroy *windows.Proc
}

// NewRapidOCREngine initializes RapidOcrOnnx.dll and PP-OCRv4 mobile models
// from <dataDir>/ocr/.
func NewRapidOCREngine(dataDir string) (*RapidOCREngine, error) {
	paths, err := ResolveRapidOCRPaths(dataDir)
	if err != nil {
		return nil, err
	}
	// Resolve onnxruntime.dll alongside RapidOcrOnnx.dll without mutating process-wide SetDllDirectory.
	dllHandle, err := windows.LoadLibraryEx(paths.DLL, 0, windows.LOAD_LIBRARY_SEARCH_DLL_LOAD_DIR|windows.LOAD_LIBRARY_SEARCH_DEFAULT_DIRS)
	if err != nil {
		return nil, fmt.Errorf("load RapidOcrOnnx.dll: %w", err)
	}
	dll := &windows.DLL{Name: paths.DLL, Handle: dllHandle}
	procInit, err := dll.FindProc("OcrInit")
	if err != nil {
		_ = dll.Release()
		return nil, fmt.Errorf("RapidOcrOnnx.dll missing export OcrInit: %w", err)
	}
	procDetect, err := dll.FindProc("OcrDetectInput")
	if err != nil {
		_ = dll.Release()
		return nil, fmt.Errorf("RapidOcrOnnx.dll missing export OcrDetectInput: %w", err)
	}
	procFree, err := dll.FindProc("OcrFreeResult")
	if err != nil {
		_ = dll.Release()
		return nil, fmt.Errorf("RapidOcrOnnx.dll missing export OcrFreeResult: %w", err)
	}
	procDestroy, err := dll.FindProc("OcrDestroy")
	if err != nil {
		_ = dll.Release()
		return nil, fmt.Errorf("RapidOcrOnnx.dll missing export OcrDestroy: %w", err)
	}

	detB := cStringBytes(paths.DetModel)
	clsPath := ""
	if st, err := os.Stat(paths.ClsModel); err == nil && !st.IsDir() && st.Size() > 0 {
		clsPath = paths.ClsModel
	}
	clsB := cStringBytes(clsPath)
	recB := cStringBytes(paths.RecModel)
	keysB := cStringBytes(paths.KeysPath)
	handle, _, callErr := procInit.Call(
		uintptr(unsafe.Pointer(&detB[0])),
		uintptr(unsafe.Pointer(&clsB[0])),
		uintptr(unsafe.Pointer(&recB[0])),
		uintptr(unsafe.Pointer(&keysB[0])),
		uintptr(int32(4)),
	)
	if handle == 0 {
		_ = dll.Release()
		return nil, fmt.Errorf("OcrInit returned null handle: %v", callErr)
	}
	return &RapidOCREngine{
		dll:         dll,
		handle:      handle,
		procInit:    procInit,
		procDetect:  procDetect,
		procFree:    procFree,
		procDestroy: procDestroy,
	}, nil
}

func (e *RapidOCREngine) Name() string      { return "rapidocr" }
func (e *RapidOCREngine) MaxDimension() int { return 4096 }

func (e *RapidOCREngine) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil
	}
	e.closed = true
	if e.handle != 0 && e.procDestroy != nil {
		_, _, _ = e.procDestroy.Call(e.handle)
		e.handle = 0
	}
	if e.dll != nil {
		_ = e.dll.Release()
		e.dll = nil
	}
	return nil
}

func (e *RapidOCREngine) Recognize(ctx context.Context, img image.Image) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if img == nil {
		return Result{}, errors.New("rapidocr: nil image")
	}
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		return Result{}, fmt.Errorf("rapidocr encode png: %w", err)
	}
	raw := pngBuf.Bytes()
	if len(raw) == 0 {
		return Result{}, errors.New("rapidocr: empty encoded image")
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed || e.handle == 0 {
		return Result{}, errors.New("rapidocr: engine is closed")
	}
	param := rapidOCRParam{
		Padding:        50,
		MaxSideLen:     1024,
		BoxScoreThresh: 0.5,
		BoxThresh:      0.3,
		UnClipRatio:    1.6,
		DoAngle:        0,
		MostAngle:      0,
	}
	input := rapidOCRInput{
		Type:       1, // encoded image bytes (PNG)
		DataLength: int32(len(raw)),
		Data:       &raw[0],
		Channels:   3,
	}
	var res rapidOCRResult
	ok, _, _ := e.procDetect.Call(
		e.handle,
		uintptr(unsafe.Pointer(&input)),
		uintptr(unsafe.Pointer(&param)),
		uintptr(unsafe.Pointer(&res)),
	)
	runtime.KeepAlive(raw)
	runtime.KeepAlive(&input)
	defer func() {
		if res.StrRes != nil {
			_, _, _ = e.procFree.Call(uintptr(unsafe.Pointer(&res)))
		}
	}()
	if ok == 0 || res.StrRes == nil {
		return Result{Backend: "rapidocr"}, nil
	}
	text := readCString(res.StrRes)
	return parseRapidOCROutput(text), nil
}

func cStringBytes(s string) []byte {
	return append([]byte(s), 0)
}

func readCString(ptr *byte) string {
	if ptr == nil {
		return ""
	}
	var out []byte
	for i := uintptr(0); i < 4<<20; i++ {
		b := *(*byte)(unsafe.Add(unsafe.Pointer(ptr), i))
		if b == 0 {
			break
		}
		out = append(out, b)
	}
	return string(out)
}

func parseRapidOCROutput(raw string) Result {
	out := Result{Backend: "rapidocr"}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return out
	}
	// Try structured JSON format first (if wrapped by RapidOcrOnnx JSON mode).
	var payload struct {
		Data []struct {
			Box  [][]float64 `json:"box"`
			Text string      `json:"text"`
		} `json:"data"`
	}
	if strings.HasPrefix(trimmed, "{") && json.Unmarshal([]byte(trimmed), &payload) == nil && len(payload.Data) > 0 {
		var texts []string
		for _, item := range payload.Data {
			var r image.Rectangle
			for idx, pt := range item.Box {
				if len(pt) < 2 {
					continue
				}
				p := image.Pt(int(pt[0]), int(pt[1]))
				if idx == 0 {
					r = image.Rectangle{Min: p, Max: p.Add(image.Pt(1, 1))}
				} else {
					r = r.Union(image.Rectangle{Min: p, Max: p.Add(image.Pt(1, 1))})
				}
			}
			t := strings.TrimSpace(item.Text)
			if t == "" {
				continue
			}
			texts = append(texts, t)
			out.Lines = append(out.Lines, Line{
				Text:  t,
				Rect:  r,
				Words: []Word{{Text: t, Rect: r}},
			})
		}
		out.Text = strings.Join(texts, "\n")
		return out
	}
	// Plain newline-delimited fallback.
	out.Text = trimmed
	for _, line := range strings.Split(trimmed, "\n") {
		if s := strings.TrimSpace(line); s != "" {
			out.Lines = append(out.Lines, Line{Text: s})
		}
	}
	return out
}

// RapidOCRPaths lists the expected files inside <dataDir>/ocr/.
type RapidOCRPaths struct {
	Dir      string
	DLL      string
	ONNXDLL  string
	DetModel string
	ClsModel string
	RecModel string
	KeysPath string
}

// ResolveRapidOCRPaths locates the installed RapidOCR ONNX DLL and PP-OCRv4 models.
func ResolveRapidOCRPaths(dataDir string) (RapidOCRPaths, error) {
	trimmed := strings.TrimSpace(dataDir)
	if trimmed == "" {
		return RapidOCRPaths{}, errors.New("missing RapidOCR data directory")
	}
	dir := filepath.Join(trimmed, "ocr")
	p := RapidOCRPaths{
		Dir:      dir,
		DLL:      filepath.Join(dir, "RapidOcrOnnx.dll"),
		ONNXDLL:  filepath.Join(dir, "onnxruntime.dll"),
		DetModel: filepath.Join(dir, "ch_PP-OCRv4_det_infer.onnx"),
		ClsModel: filepath.Join(dir, "ch_ppocr_mobile_v2.0_cls_infer.onnx"),
		RecModel: filepath.Join(dir, "ch_PP-OCRv4_rec_infer.onnx"),
		KeysPath: filepath.Join(dir, "ppocr_keys_v1.txt"),
	}
	for _, req := range []string{p.DLL, p.DetModel, p.RecModel, p.KeysPath} {
		if st, err := os.Stat(req); err != nil || st.IsDir() || st.Size() == 0 {
			return RapidOCRPaths{}, fmt.Errorf("missing RapidOCR file %s", filepath.Base(req))
		}
	}
	return p, nil
}

// IsRapidOCRInstalled reports whether all required RapidOCR files exist in dataDir.
func IsRapidOCRInstalled(dataDir string) bool {
	if strings.TrimSpace(dataDir) == "" {
		return false
	}
	_, err := ResolveRapidOCRPaths(dataDir)
	return err == nil
}
