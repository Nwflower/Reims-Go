//go:build windows

package webcam

import (
	"bytes"
	"context"
	"image/jpeg"
	"runtime"
	"testing"
	"time"
	"unsafe"
)

func makeTopBottomBGR32(w, h int) []byte {
	buf := make([]byte, w*h*4)
	for y := range h {
		// Top half red (B=0,G=0,R=255), bottom half blue (B=255,G=0,R=0).
		var b, g, r byte = 255, 0, 0
		if y < h/2 {
			b, g, r = 0, 0, 255
		}
		for x := range w {
			off := (y*w + x) * 4
			buf[off] = b
			buf[off+1] = g
			buf[off+2] = r
			buf[off+3] = 255
		}
	}
	return buf
}

func makeBottomUpBGR32(topDown []byte, w, h int) []byte {
	stride := w * 4
	out := make([]byte, len(topDown))
	for y := range h {
		copy(out[y*stride:(y+1)*stride], topDown[(h-1-y)*stride:(h-y)*stride])
	}
	return out
}

func TestWICEncodeTopDownAndBottomUp(t *testing.T) {
	if unsafe.Sizeof(propBag2{}) != 40 || unsafe.Sizeof(winVariant{}) != 24 {
		t.Fatalf("unexpected x64 COM struct sizes: propBag2=%d winVariant=%d", unsafe.Sizeof(propBag2{}), unsafe.Sizeof(winVariant{}))
	}
	if unsafe.Sizeof(processPowerThrottlingState{}) != 12 {
		t.Fatalf("unexpected processPowerThrottlingState size: %d", unsafe.Sizeof(processPowerThrottlingState{}))
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	hr, _, _ := procCoInitializeEx.Call(0, coinitMultithreaded)
	comInit := int32(uint32(hr)) >= 0
	if !comInit && uint32(hr) != hrRPCChangedMode {
		t.Fatalf("CoInitializeEx failed: 0x%08x", uint32(hr))
	}
	if comInit {
		defer procCoUninitialize.Call()
	}

	enc, err := NewWICJPEGEncoder(0.55)
	if err != nil {
		t.Fatalf("NewWICJPEGEncoder: %v", err)
	}
	defer enc.Close()

	const w, h = 320, 240
	topDown := makeTopBottomBGR32(w, h)
	bottomUp := makeBottomUpBGR32(topDown, w, h)

	for _, tc := range []struct {
		name   string
		pixels []byte
		stride int32
	}{
		{name: "top-down", pixels: topDown, stride: int32(w * 4)},
		{name: "bottom-up", pixels: bottomUp, stride: -int32(w * 4)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			jpg, err := enc.EncodeBGR32(tc.pixels, w, h, tc.stride)
			if err != nil {
				t.Fatalf("EncodeBGR32: %v", err)
			}
			img, err := jpeg.Decode(bytes.NewReader(jpg))
			if err != nil {
				t.Fatalf("jpeg.Decode: %v", err)
			}
			if img.Bounds().Dx() != w || img.Bounds().Dy() != h {
				t.Fatalf("unexpected decoded size: %v", img.Bounds())
			}
			tr, _, tb, _ := img.At(w/2, 20).RGBA()
			br, _, bb, _ := img.At(w/2, h-20).RGBA()
			if tr <= tb || bb <= br {
				t.Fatalf("orientation wrong: top=(R=%d B=%d) bottom=(R=%d B=%d)", tr>>8, tb>>8, br>>8, bb>>8)
			}
		})
	}
}

func TestWIC720pLatencyAndSize(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	hr, _, _ := procCoInitializeEx.Call(0, coinitMultithreaded)
	comInit := int32(uint32(hr)) >= 0
	if !comInit && uint32(hr) != hrRPCChangedMode {
		t.Fatalf("CoInitializeEx failed: 0x%08x", uint32(hr))
	}
	if comInit {
		defer procCoUninitialize.Call()
	}

	enc, err := NewWICJPEGEncoder(0.55)
	if err != nil {
		t.Fatalf("NewWICJPEGEncoder: %v", err)
	}
	defer enc.Close()

	const w, h = 1280, 720
	frame := makeTopBottomBGR32(w, h)
	// Warmup
	if _, err := enc.EncodeBGR32(frame, w, h, w*4); err != nil {
		t.Fatalf("warmup encode: %v", err)
	}
	start := time.Now()
	const n = 5
	var total int
	for range n {
		jpg, err := enc.EncodeBGR32(frame, w, h, w*4)
		if err != nil {
			t.Fatalf("encode: %v", err)
		}
		total += len(jpg)
	}
	avgMS := float64(time.Since(start).Nanoseconds()) / float64(n) / 1e6
	avgKB := float64(total) / float64(n) / 1024
	t.Logf("WIC 1280x720@0.55 avg=%.2fms size=%.1fKB", avgMS, avgKB)
	if avgKB < 1 || avgKB > 250 {
		t.Fatalf("unexpected JPEG size: %.1f KB", avgKB)
	}
}

func TestLatestFrameWinsOverwrite(t *testing.T) {
	slot := newLatestFrameSlot(3)
	defer slot.close()

	for seq := uint64(1); seq <= 3; seq++ {
		buf := slot.acquireBuffer(4)
		buf[0] = byte(seq)
		slot.push(encJob{rawSeq: seq, frame: buf})
	}
	job, ok := slot.pop(context.Background())
	if !ok {
		t.Fatal("expected job from slot")
	}
	if job.rawSeq != 3 || job.frame[0] != 3 {
		t.Fatalf("expected latest frame 3, got seq=%d val=%d", job.rawSeq, job.frame[0])
	}
}
