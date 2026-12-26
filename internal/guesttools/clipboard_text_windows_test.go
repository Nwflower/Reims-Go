//go:build windows

package guesttools

import (
	"bytes"
	"errors"
	"net/http"
	"slices"
	"testing"
)

func TestReadUnicodeTextWordsLimits(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		got, err := readUnicodeTextWords(0, 16, func([]uint16, uintptr) {
			t.Fatal("copyAt must not be called for empty buffer")
		})
		if err != nil || got != nil {
			t.Fatalf("got (%v, %v), want (nil, nil)", got, err)
		}
	})

	t.Run("within limit", func(t *testing.T) {
		src := []uint16{'o', 'k', 0, 'x'}
		got, err := readUnicodeTextWords(uintptr(len(src)), 16, func(dst []uint16, off uintptr) {
			copy(dst, src[int(off):])
		})
		if err != nil || !slices.Equal(got, src) {
			t.Fatalf("got (%v, %v), want (%v, nil)", got, err, src)
		}
	})

	t.Run("oversized global allocation with NUL inside limit", func(t *testing.T) {
		const maxWords = unicodeTextScanChunkWords + 32
		src := make([]uint16, maxWords+64)
		for i := range src {
			src[i] = 'a'
		}
		nulIdx := unicodeTextScanChunkWords + 10
		src[nulIdx] = 0

		got, err := readUnicodeTextWords(uintptr(len(src)), maxWords, func(dst []uint16, off uintptr) {
			copy(dst, src[int(off):])
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !slices.Equal(got, src[:nulIdx+1]) {
			t.Fatalf("got %d words, want %d words through NUL", len(got), nulIdx+1)
		}
	})

	t.Run("oversized without NUL inside limit rejected", func(t *testing.T) {
		const maxWords = unicodeTextScanChunkWords + 16
		src := make([]uint16, maxWords+32)
		for i := range src {
			src[i] = 'a'
		}
		// Simulate a surrogate pair straddling the maxWords boundary.
		src[maxWords-1] = 0xD83D
		src[maxWords] = 0xDE00
		src[len(src)-1] = 0

		got, err := readUnicodeTextWords(uintptr(len(src)), maxWords, func(dst []uint16, off uintptr) {
			copy(dst, src[int(off):])
		})
		if !errors.Is(err, errClipboardTooLarge) || got != nil {
			t.Fatalf("got (%v, %v), want (nil, errClipboardTooLarge)", got, err)
		}
	})
}

func TestWindowsClipboardSnapshotOversizedTextRejected(t *testing.T) {
	const pngFormat = 0xc000

	t.Run("text only caches ClipEmpty and skips images", func(t *testing.T) {
		reads := 0
		reader := clipboardSnapshotReader{
			withClipboard: func(read func() error) error { return read() },
			sequence:      func() uint32 { return 42 },
			available: func(format uintptr) bool {
				return format == cfUnicodeText || format == pngFormat || format == cfDIB
			},
			readText: func() ([]uint16, error) {
				return nil, errClipboardTooLarge
			},
			readBytes: func(format uintptr, _ int) ([]byte, bool, error) {
				t.Fatalf("unexpected readBytes(%#x) after oversized text", format)
				return nil, false, nil
			},
		}
		clip := &windowsClipboardSyncFixture{memClipboard: &memClipboard{seq: 42}}
		srv := newClipboardTestServer(clip)
		readSnapshot := func(wantImage, wantFiles bool) (clipboardSnapshot, uint32, error) {
			reads++
			return reader.read(wantImage, wantFiles, pngFormat)
		}

		for range 2 {
			payload, seq, hash, err := clip.cache.readForSync(true, true, reader.sequence, readSnapshot, payloadHash)
			if err != nil || seq != 42 || hash != "" || payload.Kind != ClipEmpty || len(payload.Data) != 0 {
				t.Fatalf("got (%+v, seq=%d, hash=%q, err=%v), want ClipEmpty with empty hash", payload, seq, hash, err)
			}
		}
		if reads != 1 || !clip.cache.valid {
			t.Fatalf("reads=%d cache.valid=%t, want 1 and true", reads, clip.cache.valid)
		}

		clip.snapshot = clipboardSnapshot{}
		resp := clipboardRequest(t, srv, http.MethodGet, "?accept=image", "", "", nil)
		if resp.Code != http.StatusNotModified || resp.Body.Len() != 0 {
			t.Fatalf("GET /clipboard = %d (%d bytes), want 304 empty", resp.Code, resp.Body.Len())
		}
	})

	t.Run("files preserved when companion text is oversized", func(t *testing.T) {
		paths := []string{`C:\example.txt`}
		rawFiles := testDropFilesBytes(paths, true)
		reader := clipboardSnapshotReader{
			withClipboard: func(read func() error) error { return read() },
			sequence:      func() uint32 { return 43 },
			available: func(format uintptr) bool {
				return format == cfHDrop || format == cfUnicodeText || format == pngFormat
			},
			readBytes: func(format uintptr, _ int) ([]byte, bool, error) {
				if format == cfHDrop {
					return rawFiles, false, nil
				}
				t.Fatalf("unexpected readBytes(%#x)", format)
				return nil, false, nil
			},
			readText: func() ([]uint16, error) {
				return nil, errClipboardTooLarge
			},
		}
		snap, seq, err := reader.read(true, true, pngFormat)
		if err != nil || seq != 43 {
			t.Fatalf("read = (seq=%d, err=%v), want seq=43 nil", seq, err)
		}
		if !slices.Equal(snap.files, paths) {
			t.Fatalf("files = %q, want %q", snap.files, paths)
		}
		if payload := snap.payload(); payload.Kind != ClipEmpty {
			t.Fatalf("companion payload = %+v, want ClipEmpty", payload)
		}
	})
}

func TestWindowsClipboardPayloadRejectsOversizedDecodedUTF8(t *testing.T) {
	// '中' is 1 UTF-16 code unit (2 bytes) but 3 UTF-8 bytes, so MaxClipboardBytes/3 + 1
	// code units fits well under maxUnicodeTextWords yet exceeds MaxClipboardBytes in UTF-8.
	overCount := MaxClipboardBytes/3 + 1
	overWords := make([]uint16, overCount+1)
	for i := range overCount {
		overWords[i] = '中'
	}
	overSnap := clipboardSnapshot{kind: ClipText, text: overWords}
	if got := overSnap.payload(); got.Kind != ClipEmpty || len(got.Data) != 0 {
		t.Fatalf("oversized UTF-8 text returned %+v, want ClipEmpty", got)
	}

	exactWords := make([]uint16, MaxClipboardBytes+1)
	for i := range MaxClipboardBytes {
		exactWords[i] = 'a'
	}
	exactSnap := clipboardSnapshot{kind: ClipText, text: exactWords}
	got := exactSnap.payload()
	if got.Kind != ClipText || len(got.Data) != MaxClipboardBytes || !bytes.Equal(got.Data, bytes.Repeat([]byte{'a'}, MaxClipboardBytes)) {
		t.Fatalf("exact-limit text = (kind=%s, len=%d), want ClipText len=%d", got.Kind, len(got.Data), MaxClipboardBytes)
	}
}
