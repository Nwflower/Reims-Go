//go:build windows

package guesttools

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"
)

var (
	user32                         = syscall.NewLazyDLL("user32.dll")
	procCreateWindowExW            = user32.NewProc("CreateWindowExW")
	procDestroyWindow              = user32.NewProc("DestroyWindow")
	procGetMessageW                = user32.NewProc("GetMessageW")
	procDispatchMessageW           = user32.NewProc("DispatchMessageW")
	procPostMessageW               = user32.NewProc("PostMessageW")
	procOpenClipboard              = user32.NewProc("OpenClipboard")
	procCloseClipboard             = user32.NewProc("CloseClipboard")
	procEmptyClipboard             = user32.NewProc("EmptyClipboard")
	procGetClipboardData           = user32.NewProc("GetClipboardData")
	procSetClipboardData           = user32.NewProc("SetClipboardData")
	procIsClipboardFormatAvail     = user32.NewProc("IsClipboardFormatAvailable")
	procGetClipboardSequenceNumber = user32.NewProc("GetClipboardSequenceNumber")
	procRegisterClipboardFormatW   = user32.NewProc("RegisterClipboardFormatW")

	kernel32         = syscall.NewLazyDLL("kernel32.dll")
	procGlobalAlloc  = kernel32.NewProc("GlobalAlloc")
	procGlobalFree   = kernel32.NewProc("GlobalFree")
	procGlobalLock   = kernel32.NewProc("GlobalLock")
	procGlobalUnlock = kernel32.NewProc("GlobalUnlock")
	procGlobalSize   = kernel32.NewProc("GlobalSize")
	procRtlMoveMem   = kernel32.NewProc("RtlMoveMemory")

	pngFormatOnce sync.Once
	pngFormatID   uintptr
	pngFormatErr  error

	clipboardWorkerOnce sync.Once
	clipOwnerHWND       uintptr
	clipboardJobs       = make(chan func(uintptr))
	clipboardWorkerDone = make(chan struct{})
	clipboardWorkerErr  error
)

const (
	cfDIB         = 8
	cfUnicodeText = 13
	gmemMoveable  = 0x0002
	hwndMessage   = ^uintptr(2)
	wmClipJob     = 0x8000 // WM_APP
	maxDIBBytes   = 128 << 20
)

type OSClipboard struct{}

type clipboardWindowMessage struct {
	hwnd     uintptr
	message  uint32
	wParam   uintptr
	lParam   uintptr
	time     uint32
	x, y     int32
	lPrivate uint32
}

func runClipboardWorker(ready chan<- struct{}) {
	runtime.LockOSThread()
	defer close(clipboardWorkerDone)
	class := [...]uint16{'S', 'T', 'A', 'T', 'I', 'C', 0}
	hwnd, _, err := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(&class[0])), 0, 0,
		0, 0, 0, 0, hwndMessage, 0, 0, 0)
	clipOwnerHWND = hwnd
	close(ready)
	if hwnd == 0 {
		clipboardWorkerErr = fmt.Errorf("CreateWindowExW: %w", err)
		return
	}
	defer procDestroyWindow.Call(hwnd)

	// Keep dispatching messages such as WM_DESTROYCLIPBOARD while idle.
	for {
		var msg clipboardWindowMessage
		result, _, err := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		switch int32(result) {
		case -1:
			clipboardWorkerErr = fmt.Errorf("GetMessageW: %w", err)
			return
		case 0:
			clipboardWorkerErr = errors.New("clipboard worker window quit")
			return
		}
		if msg.hwnd == hwnd && msg.message == wmClipJob {
			job := <-clipboardJobs
			job(hwnd)
		} else {
			procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
		}
	}
}

func onClipboardThread(job func(uintptr) error) error {
	clipboardWorkerOnce.Do(func() {
		ready := make(chan struct{})
		go runClipboardWorker(ready)
		<-ready
	})
	if clipOwnerHWND == 0 {
		<-clipboardWorkerDone
		return clipboardWorkerErr
	}
	if ok, _, err := procPostMessageW.Call(clipOwnerHWND, wmClipJob, 0, 0); ok == 0 {
		return fmt.Errorf("PostMessageW: %w", err)
	}
	result := make(chan error, 1)
	select {
	case clipboardJobs <- func(hwnd uintptr) { result <- job(hwnd) }:
		return <-result
	case <-clipboardWorkerDone:
		return clipboardWorkerErr
	}
}

func withOpenClipboard(hwnd uintptr, job func() error) (err error) {
	for attempt := 0; ; attempt++ {
		ok, _, openErr := procOpenClipboard.Call(hwnd)
		if ok != 0 {
			break
		}
		if attempt == 4 {
			return fmt.Errorf("OpenClipboard: %w", openErr)
		}
		time.Sleep(15 * time.Millisecond)
	}
	defer func() {
		if ok, _, closeErr := procCloseClipboard.Call(); ok == 0 {
			err = errors.Join(err, fmt.Errorf("CloseClipboard: %w", closeErr))
		}
	}()
	return job()
}

func registerPNGFormat() (uintptr, error) {
	pngFormatOnce.Do(func() {
		name := [...]uint16{'P', 'N', 'G', 0}
		id, _, err := procRegisterClipboardFormatW.Call(uintptr(unsafe.Pointer(&name[0])))
		pngFormatID = id
		if id == 0 {
			pngFormatErr = fmt.Errorf("RegisterClipboardFormatW: %w", err)
		}
	})
	return pngFormatID, pngFormatErr
}

func (OSClipboard) SequenceNumber() uint32 {
	r, _, _ := procGetClipboardSequenceNumber.Call()
	return uint32(r)
}

func unlockClipboardMem(h uintptr) error {
	// A zero return with no error means the last lock was released.
	if ok, _, err := procGlobalUnlock.Call(h); ok == 0 && err != syscall.Errno(0) {
		return fmt.Errorf("GlobalUnlock: %w", err)
	}
	return nil
}

func readClipboardImageLocked(format uintptr, maxBytes int) ([]byte, error) {
	h, _, _ := procGetClipboardData.Call(format)
	if h == 0 {
		return nil, nil
	}
	size, _, _ := procGlobalSize.Call(h)
	if size == 0 || size > uintptr(maxBytes) {
		return nil, nil
	}
	ptr, _, _ := procGlobalLock.Call(h)
	if ptr == 0 {
		return nil, nil
	}
	buf := make([]byte, int(size))
	procRtlMoveMem.Call(uintptr(unsafe.Pointer(&buf[0])), ptr, size)
	return buf, unlockClipboardMem(h)
}

func readUnicodeTextLocked() ([]uint16, error) {
	h, _, err := procGetClipboardData.Call(cfUnicodeText)
	if h == 0 {
		return nil, fmt.Errorf("GetClipboardData: %w", err)
	}
	size, _, _ := procGlobalSize.Call(h)
	if size < 2 {
		return nil, nil
	}
	ptr, _, err := procGlobalLock.Call(h)
	if ptr == 0 {
		return nil, fmt.Errorf("GlobalLock: %w", err)
	}
	// UTF-16 CRLF takes up to four bytes per normalized UTF-8 byte.
	words := make([]uint16, min(size/2, MaxClipboardBytes*2+1))
	procRtlMoveMem.Call(uintptr(unsafe.Pointer(&words[0])), ptr, uintptr(len(words)*2))
	return words, unlockClipboardMem(h)
}

func decodeClipboardText(words []uint16) string {
	n := 0
	for n < len(words) && words[n] != 0 {
		n++
	}
	return strings.ReplaceAll(string(utf16.Decode(words[:n])), "\r\n", "\n")
}

// ReadText reads UTF-8 text from the Windows clipboard, normalizing CRLF to LF.
func (OSClipboard) ReadText() (string, error) {
	var words []uint16
	err := onClipboardThread(func(hwnd uintptr) error {
		return withOpenClipboard(hwnd, func() error {
			if avail, _, _ := procIsClipboardFormatAvail.Call(cfUnicodeText); avail == 0 {
				return nil
			}
			var err error
			words, err = readUnicodeTextLocked()
			return err
		})
	})
	if err != nil {
		return "", err
	}
	return decodeClipboardText(words), nil
}

type clipboardSnapshot struct {
	text []uint16
	png  []byte
	dib  []byte
	kind ClipKind
}

func (snap clipboardSnapshot) payload() ClipPayload {
	if snap.kind == ClipText && len(snap.text) > 0 && snap.text[0] != 0 {
		return ClipPayload{Kind: ClipText, Data: []byte(decodeClipboardText(snap.text))}
	}
	if data, ok := TrimPNG(snap.png); ok {
		return ClipPayload{Kind: ClipPNG, Data: data}
	}
	if len(snap.dib) > 0 {
		if data, err := DecodeDIBToPNG(snap.dib); err == nil && len(data) <= MaxClipboardBytes {
			return ClipPayload{Kind: ClipPNG, Data: data}
		}
	}
	return ClipPayload{Kind: snap.kind}
}

func (snap *clipboardSnapshot) readImagesLocked(wantImage bool, pngFormat uintptr, available func(uintptr) bool, readImage func(uintptr, int) ([]byte, error)) error {
	if pngFormat != 0 && available(pngFormat) {
		snap.kind = ClipEmpty
		if !wantImage {
			return nil
		}
		var err error
		snap.png, err = readImage(pngFormat, MaxClipboardBytes)
		if err != nil {
			return err
		}
	}
	// Keep the DIB from this snapshot in case the PNG fails validation after close.
	if available(cfDIB) {
		snap.kind = ClipEmpty
		if wantImage {
			var err error
			snap.dib, err = readImage(cfDIB, maxDIBBytes)
			return err
		}
	}
	return nil
}

// Read inspects the Windows clipboard and returns either UTF-8 text or a PNG image.
func (c OSClipboard) Read() (ClipPayload, error) {
	payload, _, err := c.readClipboard(true)
	return payload, err
}

func (c OSClipboard) readClipboard(wantImage bool) (ClipPayload, uint32, error) {
	pngFormat, _ := registerPNGFormat()
	var snap clipboardSnapshot
	var seq uint32
	err := onClipboardThread(func(hwnd uintptr) error {
		return withOpenClipboard(hwnd, func() error {
			defer func() { seq = c.SequenceNumber() }()
			if avail, _, _ := procIsClipboardFormatAvail.Call(cfUnicodeText); avail != 0 {
				var err error
				snap.text, err = readUnicodeTextLocked()
				if err != nil {
					return err
				}
				snap.kind = ClipText
				if len(snap.text) > 0 && snap.text[0] != 0 {
					return nil
				}
			}
			return snap.readImagesLocked(wantImage, pngFormat, func(format uintptr) bool {
				avail, _, _ := procIsClipboardFormatAvail.Call(format)
				return avail != 0
			}, readClipboardImageLocked)
		})
	})
	if err != nil {
		return ClipPayload{}, seq, err
	}
	return snap.payload(), seq, nil
}

type clipboardMem struct {
	format uintptr
	handle uintptr
}

func freeClipboardMem(h uintptr) error {
	if result, _, err := procGlobalFree.Call(h); result != 0 {
		return fmt.Errorf("GlobalFree: %w", err)
	}
	return nil
}

func prepareClipboardMem(format, size uintptr, src unsafe.Pointer) (clipboardMem, error) {
	h, _, err := procGlobalAlloc.Call(gmemMoveable, size)
	if h == 0 {
		return clipboardMem{}, fmt.Errorf("GlobalAlloc: %w", err)
	}
	ptr, _, err := procGlobalLock.Call(h)
	if ptr == 0 {
		return clipboardMem{}, errors.Join(fmt.Errorf("GlobalLock: %w", err), freeClipboardMem(h))
	}
	procRtlMoveMem.Call(ptr, uintptr(src), size)
	if err := unlockClipboardMem(h); err != nil {
		return clipboardMem{}, errors.Join(err, freeClipboardMem(h))
	}
	return clipboardMem{format: format, handle: h}, nil
}

// WriteText writes UTF-8 text as CF_UNICODETEXT, with CRLF for Windows apps.
func (c OSClipboard) WriteText(text string) error {
	_, err := c.writeClipboard(ClipPayload{Kind: ClipText, Data: []byte(text)}, nil)
	return err
}

// WritePNG writes an image in both native "PNG" and 32-bit CF_DIB formats.
func (c OSClipboard) WritePNG(pngBytes []byte) error {
	_, err := c.writeClipboard(ClipPayload{Kind: ClipPNG, Data: pngBytes}, nil)
	return err
}

func (c OSClipboard) writeClipboard(payload ClipPayload, baseSeq *uint32) (seq uint32, err error) {
	var mem []clipboardMem
	defer func() {
		for _, item := range mem {
			if item.handle != 0 {
				if freeErr := freeClipboardMem(item.handle); freeErr != nil {
					err = errors.Join(err, freeErr)
				}
			}
		}
	}()
	if len(payload.Data) > MaxClipboardBytes {
		return 0, fmt.Errorf("clipboard payload exceeds %d bytes", MaxClipboardBytes)
	}
	if payload.Kind == ClipPNG {
		dib, err := EncodePNGToDIB(payload.Data)
		if err != nil {
			return 0, err
		}
		format, err := registerPNGFormat()
		if err != nil {
			return 0, err
		}
		pngMem, err := prepareClipboardMem(format, uintptr(len(payload.Data)), unsafe.Pointer(&payload.Data[0]))
		if err != nil {
			return 0, err
		}
		mem = append(mem, pngMem)
		dibMem, err := prepareClipboardMem(cfDIB, uintptr(len(dib)), unsafe.Pointer(&dib[0]))
		if err != nil {
			return 0, err
		}
		mem = append(mem, dibMem)
	} else {
		norm := strings.ReplaceAll(strings.ReplaceAll(string(payload.Data), "\r\n", "\n"), "\n", "\r\n")
		words := append(utf16.Encode([]rune(norm)), 0)
		textMem, err := prepareClipboardMem(cfUnicodeText, uintptr(len(words)*2), unsafe.Pointer(&words[0]))
		if err != nil {
			return 0, err
		}
		mem = append(mem, textMem)
	}

	err = onClipboardThread(func(hwnd uintptr) error {
		return withOpenClipboard(hwnd, func() error {
			seq = c.SequenceNumber()
			if baseSeq != nil && seq != *baseSeq {
				return errClipboardConflict
			}
			if ok, _, err := procEmptyClipboard.Call(); ok == 0 {
				return fmt.Errorf("EmptyClipboard: %w", err)
			}
			var writeErr error
			for i := range mem {
				item := &mem[i]
				if ok, _, err := procSetClipboardData.Call(item.format, item.handle); ok == 0 {
					writeErr = errors.Join(writeErr, fmt.Errorf("SetClipboardData(%d): %w", item.format, err))
				} else {
					item.handle = 0 // The system now owns the handle.
				}
			}
			seq = c.SequenceNumber()
			return writeErr
		})
	})
	return seq, err
}
