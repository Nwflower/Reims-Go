package appwindow

import (
	"image"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Nwflower/reims-go/internal/thumb"
)

func BenchmarkViewer4K(b *testing.B) {
	path := filepath.Join(b.TempDir(), "4k.ppm")
	data := append([]byte("P6\n3840 2160\n255\n"), make([]byte, 3840*2160*3)...)
	for i := len(data) - 3840*2160*3; i < len(data); i++ {
		data[i] = byte(i)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		b.Fatal(err)
	}
	for name, crop := range map[string]image.Rectangle{"quarter": image.Rect(960, 540, 2880, 1620), "near_full": image.Rect(16, 32, 3824, 2144)} {
		b.Run(name, func(b *testing.B) {
			v := new(nativeViewer)
			for range 2 {
				img, err := thumb.LoadRegionBGRA(path, "ppm", image.Pt(3840, 2160), crop, nil)
				if err != nil {
					b.Fatal(err)
				}
				if v.bitmap == nil {
					v.bitmap = makeViewerBitmap(ViewerFrame{Image: img})
				} else {
					v.spare.Store(img)
				}
			}
			b.ReportAllocs()
			for b.Loop() {
				size, err := thumb.Size(path, "ppm")
				if err != nil || size != image.Pt(3840, 2160) {
					b.Fatal(size, err)
				}
				img, err := thumb.LoadRegionBGRA(path, "ppm", size, crop, v.spare.Swap(nil))
				if err != nil {
					b.Fatal(err)
				}
				bitmap := makeViewerBitmap(ViewerFrame{Image: img})
				v.publish(bitmap)
				if !v.acceptLatest() || len(v.bitmap.image.Pix) != crop.Dx()*crop.Dy()*4 {
					b.Fatal("bad bitmap")
				}
			}
		})
	}
}

func TestViewerRecyclesOnlyRetiredPixels(t *testing.T) {
	first, skipped, next := new(thumb.BGRA), new(thumb.BGRA), new(thumb.BGRA)
	v := &nativeViewer{bitmap: &viewerBitmap{tag: 1, image: first}}
	v.displayed = v.bitmap
	v.publish(&viewerBitmap{tag: 2, image: skipped})
	v.publish(&viewerBitmap{tag: 3, image: next})
	if v.spare.Swap(nil) != skipped || v.bitmap.image != first {
		t.Fatal("recycled a bitmap still in use")
	}
	if !v.acceptLatest() || v.spare.Swap(nil) != first || v.bitmap.image != next || v.frameTag() != 1 {
		t.Fatal("retired pixels or input mapping were lost")
	}
	v.publish(&viewerBitmap{image: first})
	v.move.Add(2)
	if v.acceptLatest() || v.bitmap.image != next || v.spare.Swap(nil) != first {
		t.Fatal("stale capture replaced selected bitmap")
	}
}

func TestViewerConcurrentPresentation(t *testing.T) {
	v := new(nativeViewer)
	const frames = 2000
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 1; i <= frames; i++ {
			img := v.spare.Swap(nil)
			if img == nil {
				img = &thumb.BGRA{Pix: make([]byte, 128)}
			}
			for j := range img.Pix {
				img.Pix[j] = byte(i)
			}
			v.publish(&viewerBitmap{tag: uint64(i), image: img})
			runtime.Gosched()
		}
	}()
	for v.frameTag() != frames {
		if !v.acceptLatest() {
			runtime.Gosched()
			continue
		}
		v.displayed = v.bitmap
		for _, pixel := range v.bitmap.image.Pix {
			if pixel != byte(v.frameTag()) {
				t.Fatal("selected pixels changed during presentation")
			}
		}
	}
	<-done
}
