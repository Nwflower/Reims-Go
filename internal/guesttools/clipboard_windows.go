//go:build windows

package guesttools

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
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
	procGetClipboardOwner          = user32.NewProc("GetClipboardOwner")
	procGetOpenClipboardWindow     = user32.NewProc("GetOpenClipboardWindow")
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
	cfDIB                     = 8
	cfUnicodeText             = 13
	cfHDrop                   = 15
	gmemMoveable              = 0x0002
	hwndMessage               = ^uintptr(2)
	wmClipJob                 = 0x8000 // WM_APP
	maxDIBBytes               = 128 << 20
	maxUnicodeTextWords       = MaxClipboardBytes*2 + 1
	unicodeTextScanChunkWords = 32768
)

var errClipboardTooLarge = fmt.Errorf("clipboard payload exceeds %d bytes", MaxClipboardBytes)

type OSClipboard struct {
	cache clipboardCache
}

type clipboardCache struct {
	mu       sync.Mutex
	valid    bool
	seq      uint32
	hasImage bool
	hasFiles bool
	payload  ClipPayload
	hash     string
	files    []string
}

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

func (*OSClipboard) SequenceNumber() uint32 {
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

func readClipboardBytesLocked(format uintptr, maxBytes int) ([]byte, bool, error) {
	h, _, _ := procGetClipboardData.Call(format)
	if h == 0 {
		return nil, true, nil
	}
	size, _, _ := procGlobalSize.Call(h)
	if size == 0 {
		return nil, true, nil
	}
	if size > uintptr(maxBytes) {
		return nil, false, nil
	}
	ptr, _, _ := procGlobalLock.Call(h)
	if ptr == 0 {
		return nil, true, nil
	}
	buf := make([]byte, int(size))
	procRtlMoveMem.Call(uintptr(unsafe.Pointer(&buf[0])), ptr, size)
	return buf, false, unlockClipboardMem(h)
}

func readUnicodeTextWords(totalWords uintptr, maxWords int, copyAt func(dst []uint16, wordOffset uintptr)) ([]uint16, error) {
	if totalWords == 0 {
		return nil, nil
	}
	if totalWords <= uintptr(maxWords) {
		words := make([]uint16, int(totalWords))
		copyAt(words, 0)
		return words, nil
	}
	// GlobalSize can exceed the NUL-terminated string due to allocator rounding
	// or pre-allocated buffers. Scan in small chunks up to maxWords before
	// rejecting so valid exact-limit text is preserved without a 64 MiB copy.
	var chunk [unicodeTextScanChunkWords]uint16
	for off := 0; off < maxWords; off += len(chunk) {
		n := min(len(chunk), maxWords-off)
		copyAt(chunk[:n], uintptr(off))
		if idx := slices.Index(chunk[:n], 0); idx >= 0 {
			words := make([]uint16, off+idx+1)
			copyAt(words, 0)
			return words, nil
		}
	}
	return nil, errClipboardTooLarge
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
	words, readErr := readUnicodeTextWords(size/2, maxUnicodeTextWords, func(dst []uint16, wordOffset uintptr) {
		procRtlMoveMem.Call(uintptr(unsafe.Pointer(&dst[0])), ptr+wordOffset*2, uintptr(len(dst)*2))
	})
	unlockErr := unlockClipboardMem(h)
	if unlockErr != nil {
		return nil, unlockErr
	}
	return words, readErr
}

func decodeClipboardText(words []uint16) string {
	n := 0
	for n < len(words) && words[n] != 0 {
		n++
	}
	return strings.ReplaceAll(string(utf16.Decode(words[:n])), "\r\n", "\n")
}

// ReadText reads UTF-8 text from the Windows clipboard, normalizing CRLF to LF.
func (*OSClipboard) ReadText() (string, error) {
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
	text := decodeClipboardText(words)
	if len(text) > MaxClipboardBytes {
		return "", errClipboardTooLarge
	}
	return text, nil
}

type clipboardSnapshot struct {
	files           []string
	text            []uint16
	png             []byte // Validated before the snapshot is returned to the cache.
	dib             []byte
	kind            ClipKind
	imageReadFailed bool
	fileReadFailed  bool
}

func parseDropFilesBytes(raw []byte) []string {
	if len(raw) < dropFilesHeaderSize || len(raw) > maxDropFilesBytes {
		return nil
	}
	offset := binary.LittleEndian.Uint32(raw)
	if offset < dropFilesHeaderSize || uint64(offset) >= uint64(len(raw)) {
		return nil
	}
	width := 1
	if binary.LittleEndian.Uint32(raw[16:]) != 0 {
		width = 2
	}
	data := raw[offset:]
	var files []string
	start := 0
	for i := 0; i+width <= len(data); i += width {
		if data[i] != 0 || (width == 2 && data[i+1] != 0) {
			continue
		}
		if start == i {
			return files // Empty name after the final NUL-terminated path.
		}
		if len(files) == MaxClipboardFiles {
			return nil
		}
		name := data[start:i]
		words := make([]uint16, len(name)/width)
		if width == 2 {
			for j := range words {
				words[j] = binary.LittleEndian.Uint16(name[2*j:])
			}
		} else {
			const cpACP = 0
			const mbErrInvalidChars = 0x8
			n, err := windows.MultiByteToWideChar(cpACP, mbErrInvalidChars, &name[0], int32(len(name)), &words[0], int32(len(words)))
			if err != nil || n == 0 {
				return nil
			}
			words = words[:n]
		}
		files = append(files, string(utf16.Decode(words)))
		start = i + width
	}
	return nil // A partial final path or missing list terminator invalidates the selection.
}

func (snap clipboardSnapshot) payload() ClipPayload {
	if snap.kind == ClipText && len(snap.text) > 0 && snap.text[0] != 0 {
		text := decodeClipboardText(snap.text)
		if len(text) > MaxClipboardBytes {
			return ClipPayload{Kind: ClipEmpty}
		}
		return ClipPayload{Kind: ClipText, Data: []byte(text)}
	}
	if len(snap.png) > 0 {
		return ClipPayload{Kind: ClipPNG, Data: snap.png}
	}
	if len(snap.dib) > 0 {
		if data, err := DecodeDIBToPNG(snap.dib); err == nil && len(data) <= MaxClipboardBytes {
			return ClipPayload{Kind: ClipPNG, Data: data}
		}
	}
	return ClipPayload{Kind: snap.kind}
}

func (snap *clipboardSnapshot) readImagesLocked(wantImage bool, pngFormat uintptr, available func(uintptr) bool, readImage func(uintptr, int) ([]byte, bool, error)) error {
	if pngFormat != 0 && available(pngFormat) {
		snap.kind = ClipEmpty
		if !wantImage {
			return nil
		}
		var err error
		snap.png, snap.imageReadFailed, err = readImage(pngFormat, MaxClipboardBytes)
		if err != nil || len(snap.png) > 0 {
			return err
		}
	}
	return snap.readDIBLocked(wantImage, available, readImage)
}

func (snap *clipboardSnapshot) readDIBLocked(wantImage bool, available func(uintptr) bool, readImage func(uintptr, int) ([]byte, bool, error)) error {
	if available(cfDIB) {
		snap.kind = ClipEmpty
		if wantImage {
			var failed bool
			var err error
			snap.dib, failed, err = readImage(cfDIB, maxDIBBytes)
			snap.imageReadFailed = snap.imageReadFailed || failed
			return err
		}
	}
	return nil
}

// Read inspects the Windows clipboard and returns file paths, UTF-8 text, or a PNG image.
func (c *OSClipboard) Read() (ClipPayload, error) {
	payload, _, err := c.readClipboard(true, true)
	return payload, err
}

func (c *OSClipboard) readClipboard(wantImage, wantFiles bool) (ClipPayload, uint32, error) {
	return c.cache.read(wantImage, wantFiles, c.SequenceNumber, c.readClipboardSnapshot)
}

func (c *OSClipboard) readClipboardForSync(wantImage, wantFiles bool) (ClipPayload, uint32, string, error) {
	return c.cache.readForSync(wantImage, wantFiles, c.SequenceNumber, c.readClipboardSnapshot, payloadHash)
}

func (c *clipboardCache) read(wantImage, wantFiles bool, sequence func() uint32, readSnapshot func(bool, bool) (clipboardSnapshot, uint32, error)) (ClipPayload, uint32, error) {
	payload, seq, _, err := c.readForSync(wantImage, wantFiles, sequence, readSnapshot, payloadHash)
	payload.Data = bytes.Clone(payload.Data)
	payload.Files = slices.Clone(payload.Files)
	if payload.companion != nil {
		companion := *payload.companion
		companion.Data = bytes.Clone(companion.Data)
		payload.companion = &companion
	}
	return payload, seq, err
}

func (c *clipboardCache) readForSync(wantImage, wantFiles bool, sequence func() uint32, readSnapshot func(bool, bool) (clipboardSnapshot, uint32, error), hashPayload func(ClipPayload) string) (ClipPayload, uint32, string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	curSeq := sequence()
	if curSeq != 0 && c.valid && c.seq == curSeq && (c.hasImage || !wantImage) && (c.hasFiles || !wantFiles) {
		payload, hash := c.payload, c.hash
		if !wantImage && payload.Kind == ClipPNG {
			payload, hash = ClipPayload{}, ""
		}
		if wantFiles {
			payload = withClipboardFiles(c.files, payload)
		}
		return payload, curSeq, hash, nil
	}

	snap, seq, err := readSnapshot(wantImage, wantFiles)
	if err != nil {
		if len(snap.files) > 0 {
			return withClipboardFiles(snap.files, ClipPayload{}), seq, "", nil
		}
		return ClipPayload{}, seq, "", err
	}
	payload := snap.payload()
	var hash string
	if payload.Kind != ClipEmpty {
		hash = hashPayload(payload)
	}
	if !(payload.Kind == ClipEmpty && snap.imageReadFailed) && !snap.fileReadFailed && seq != 0 && seq == sequence() {
		// A guest requesting only files should not evict an already validated
		// PNG. Keep coverage for both formats within the same generation.
		sameGeneration := c.valid && c.seq == seq
		if !sameGeneration || wantImage || !c.hasImage {
			c.hasImage = wantImage
			c.payload = payload
			c.hash = hash
		}
		if !sameGeneration || wantFiles {
			c.hasFiles = wantFiles
			c.files = snap.files
		}
		c.valid = true
		c.seq = seq
	}
	return withClipboardFiles(snap.files, payload), seq, hash, nil
}

func (c *OSClipboard) readClipboardSnapshot(wantImage, wantFiles bool) (clipboardSnapshot, uint32, error) {
	pngFormat, _ := registerPNGFormat()
	reader := clipboardSnapshotReader{
		withClipboard: func(read func() error) error {
			return onClipboardThread(func(hwnd uintptr) error {
				return withOpenClipboard(hwnd, read)
			})
		},
		sequence: c.SequenceNumber,
		available: func(format uintptr) bool {
			available, _, _ := procIsClipboardFormatAvail.Call(format)
			return available != 0
		},
		readText:  readUnicodeTextLocked,
		readBytes: readClipboardBytesLocked,
	}
	return reader.read(wantImage, wantFiles, pngFormat)
}

type clipboardSnapshotReader struct {
	withClipboard func(func() error) error
	sequence      func() uint32
	available     func(uintptr) bool
	readText      func() ([]uint16, error)
	readBytes     func(uintptr, int) ([]byte, bool, error)
}

func (r clipboardSnapshotReader) read(wantImage, wantFiles bool, pngFormat uintptr) (clipboardSnapshot, uint32, error) {
	var snap clipboardSnapshot
	var seq uint32
	err := r.withClipboard(func() error {
		defer func() { seq = r.sequence() }()
		if wantFiles && r.available(cfHDrop) {
			raw, failed, err := r.readBytes(cfHDrop, maxDropFilesBytes)
			if err != nil {
				return err
			}
			snap.files = parseDropFilesBytes(raw)
			snap.fileReadFailed = failed
		}
		if r.available(cfUnicodeText) {
			var err error
			snap.text, err = r.readText()
			if errors.Is(err, errClipboardTooLarge) {
				snap.kind = ClipEmpty
				return nil
			}
			if err != nil {
				return err
			}
			snap.kind = ClipText
			if len(snap.text) > 0 && snap.text[0] != 0 {
				return nil
			}
		}
		return snap.readImagesLocked(wantImage, pngFormat, r.available, r.readBytes)
	})
	if err != nil || len(snap.png) == 0 {
		return snap, seq, err
	}

	// Decode outside the Win32 clipboard lock. Reopen for DIB only when PNG
	// validation fails, and only read it from the same clipboard generation.
	validPNG, ok := ValidatePNG(snap.png)
	snap.png = validPNG
	if ok {
		return snap, seq, nil
	}
	if seq == 0 {
		snap.imageReadFailed = true
		return snap, seq, nil
	}
	err = r.withClipboard(func() error {
		if r.sequence() != seq {
			snap.imageReadFailed = true
			return nil
		}
		defer func() { seq = r.sequence() }()
		return snap.readDIBLocked(true, r.available, r.readBytes)
	})
	return snap, seq, err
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
func (c *OSClipboard) WriteText(text string) error {
	_, err := c.writeClipboard(ClipPayload{Kind: ClipText, Data: []byte(text)}, nil)
	return err
}

// WritePNG writes an image in both native "PNG" and 32-bit CF_DIB formats.
func (c *OSClipboard) WritePNG(pngBytes []byte) error {
	_, err := c.writeClipboard(ClipPayload{Kind: ClipPNG, Data: pngBytes}, nil)
	return err
}

func (c *OSClipboard) writeClipboard(payload ClipPayload, baseSeq *uint32) (seq uint32, err error) {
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
		return 0, errClipboardTooLarge
	}
	switch payload.Kind {
	case ClipPNG:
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
	case ClipFiles:
		raw, err := encodeHDropBytes(payload.Files)
		if err != nil {
			return 0, err
		}
		formatName := utf16.Encode([]rune("Preferred DropEffect\x00"))
		preferredEffect, _, err := procRegisterClipboardFormatW.Call(uintptr(unsafe.Pointer(&formatName[0])))
		if preferredEffect == 0 {
			return 0, fmt.Errorf("RegisterClipboardFormatW: %w", err)
		}
		// These files belong to the staging directory and should stay there when pasted.
		var dropEffect uint32 = 1 // DROPEFFECT_COPY
		effectMem, err := prepareClipboardMem(preferredEffect, 4, unsafe.Pointer(&dropEffect))
		if err != nil {
			return 0, err
		}
		mem = append(mem, effectMem)
		fileMem, err := prepareClipboardMem(cfHDrop, uintptr(len(raw)), unsafe.Pointer(&raw[0]))
		if err != nil {
			return 0, err
		}
		mem = append(mem, fileMem)
	case ClipText:
		norm := strings.ReplaceAll(strings.ReplaceAll(string(payload.Data), "\r\n", "\n"), "\n", "\r\n")
		words := append(utf16.Encode([]rune(norm)), 0)
		textMem, err := prepareClipboardMem(cfUnicodeText, uintptr(len(words)*2), unsafe.Pointer(&words[0]))
		if err != nil {
			return 0, err
		}
		mem = append(mem, textMem)
	case ClipEmpty:
		// Clear the clipboard without replacing staged files with an empty text item.
	default:
		return 0, errors.New("unsupported clipboard format")
	}

	c.cache.mu.Lock()
	defer c.cache.mu.Unlock()
	var cacheSeq uint32
	err = onClipboardThread(func(hwnd uintptr) error {
		if err := withOpenClipboard(hwnd, func() error {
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
					if payload.Kind == ClipFiles {
						break
					}
				} else {
					item.handle = 0 // The system now owns the handle.
				}
			}
			return writeErr
		}); err != nil {
			return err
		}
		// Closing the clipboard can synthesize formats and advance the sequence.
		seq, cacheSeq = clipboardSequenceAfterWrite(hwnd, c.SequenceNumber, func() (uintptr, uintptr) {
			owner, _, _ := procGetClipboardOwner.Call()
			openWin, _, _ := procGetOpenClipboardWindow.Call()
			return owner, openWin
		})
		return nil
	})
	c.cache.updateAfterWrite(payload, cacheSeq, err, c.SequenceNumber)
	return seq, err
}

func clipboardSequenceAfterWrite(hwnd uintptr, sequence func() uint32, windows func() (uintptr, uintptr)) (seq, cacheSeq uint32) {
	s1 := sequence()
	owner, openWin := windows()
	s2 := sequence()
	if s1 != 0 && s1 == s2 && owner == hwnd && openWin == 0 {
		return s1, s1
	}
	if s2 != 0 {
		return s2, 0
	}
	return s1, 0
}

// updateAfterWrite runs with the cache locked across the clipboard write.
func (c *clipboardCache) updateAfterWrite(payload ClipPayload, seq uint32, err error, sequence func() uint32) {
	c.valid = false
	c.payload = ClipPayload{}
	c.hash = ""
	c.files = nil
	if err != nil || payload.Kind != ClipPNG || seq == 0 || seq != sequence() {
		return
	}
	// Match the bytes returned by a clipboard read, including trimming padding.
	if png, ok := TrimPNG(payload.Data); ok {
		c.payload = ClipPayload{Kind: ClipPNG, Data: bytes.Clone(png)}
		c.hash = payloadHash(c.payload)
		c.seq = seq
		c.hasImage = true
		c.hasFiles = true
		c.valid = true
	}
}
