//go:build windows

package guesttools

import (
	"bytes"
	"sync"
	"testing"

	"golang.org/x/sys/windows"
)

func TestClipboardWorkerUsesOneThreadAndWindow(t *testing.T) {
	type owner struct {
		thread uint32
		hwnd   uintptr
	}
	const jobs = 32
	results := make(chan owner, jobs)
	var wg sync.WaitGroup
	for range jobs {
		wg.Go(func() {
			if err := onClipboardThread(func(hwnd uintptr) error {
				results <- owner{windows.GetCurrentThreadId(), hwnd}
				return nil
			}); err != nil {
				t.Errorf("clipboard worker: %v", err)
			}
		})
	}
	wg.Wait()
	close(results)
	want := <-results
	if want.thread == 0 || want.hwnd == 0 {
		t.Fatalf("expected a thread and owner window, got %+v", want)
	}
	for got := range results {
		if got != want {
			t.Errorf("clipboard job ran on %+v, want %+v", got, want)
		}
	}
}

func TestWindowsClipboardSnapshotFormats(t *testing.T) {
	origPNG := makeSamplePNG(t, 1, 2, 3)
	dib, err := EncodePNGToDIB(origPNG)
	if err != nil {
		t.Fatal(err)
	}
	dibPNG, err := DecodeDIBToPNG(dib)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		snap clipboardSnapshot
		want ClipPayload
	}{
		{"text first", clipboardSnapshot{text: []uint16{'x', 0}, png: origPNG, kind: ClipText},
			ClipPayload{Kind: ClipText, Data: []byte("x")}},
		{"empty text does not hide PNG", clipboardSnapshot{text: []uint16{0}, png: append(bytes.Clone(origPNG), 0, 0)},
			ClipPayload{Kind: ClipPNG, Data: origPNG}},
		{"bad PNG falls back to DIB", clipboardSnapshot{png: origPNG[:len(origPNG)-2], dib: dib},
			ClipPayload{Kind: ClipPNG, Data: dibPNG}},
		{"empty text is representable", clipboardSnapshot{text: []uint16{0}, kind: ClipText},
			ClipPayload{Kind: ClipText}},
		{"unusable image is skipped", clipboardSnapshot{dib: []byte{1, 2}},
			ClipPayload{Kind: ClipEmpty}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.snap.payload()
			if got.Kind != tc.want.Kind || !bytes.Equal(got.Data, tc.want.Data) {
				t.Fatalf("got %s (%d bytes), want %s (%d bytes)", got.Kind, len(got.Data), tc.want.Kind, len(tc.want.Data))
			}
		})
	}
}

func TestWindowsClipboardSnapshotSkipsDisabledImages(t *testing.T) {
	const pngFormat = 0xc000
	for _, format := range []uintptr{pngFormat, cfDIB} {
		for _, snap := range []clipboardSnapshot{{}, {text: []uint16{0}, kind: ClipText}} {
			err := snap.readImagesLocked(false, pngFormat, func(candidate uintptr) bool {
				return candidate == format
			}, func(uintptr, int) ([]byte, error) {
				t.Fatalf("disabled image format %#x must not be copied for decoding", format)
				return nil, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if got := snap.payload(); got.Kind != ClipEmpty || len(got.Data) != 0 {
				t.Fatalf("disabled image format %#x: got %+v, want ClipEmpty", format, got)
			}
		}
	}
}
