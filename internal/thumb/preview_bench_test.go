package thumb

import (
	"bufio"
	"context"
	"image"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// Original prefix scan and default PNG compression with the same crop loop.
func baselineCrop(path string, crop image.Rectangle) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r := bufio.NewReader(f)
	size, err := ppmSize(r)
	if err != nil {
		return nil, err
	}
	if _, err = io.CopyN(io.Discard, r, int64(crop.Min.Y*size.X*3)); err != nil {
		return nil, err
	}
	crop = crop.Sub(image.Pt(0, crop.Min.Y))
	img, _, err := readRows(context.Background(), f, r, size, crop, crop.Dx(), crop.Dy())
	if err != nil {
		return nil, err
	}
	return PNG(img)
}
func BenchmarkCrop3200x1800(b *testing.B) {
	path := filepath.Join(b.TempDir(), "desktop.ppm")
	pixels := make([]byte, 3200*1800*3)
	for i := range pixels {
		pixels[i] = byte((i/9600)*3 + i/32)
	}
	if err := os.WriteFile(path, append([]byte("P6\n3200 1800\n255\n"), pixels...), 0600); err != nil {
		b.Fatal(err)
	}
	crop := image.Rect(1300, 1400, 1750, 1630)
	b.Run("CopyN_PNG", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := baselineCrop(path, crop); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("Seek_PNGFast", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			img, _, _, err := LoadRegionFrame(path, "ppm", &crop, 0)
			if err != nil {
				b.Fatal(err)
			}
			if _, err = PNGFast(img); err != nil {
				b.Fatal(err)
			}
		}
	})
}
