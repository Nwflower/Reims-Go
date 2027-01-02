package thumb

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

func TestLoadRegionBGRA(t *testing.T) {
	path := filepath.Join(t.TempDir(), "screen")
	size := image.Pt(400, 320)
	data := ppm(size.X, size.Y, func(x, y int) [3]byte { return [3]byte{byte(x), byte(y), 77} })
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	crop := image.Rect(5, 13, 305, 303)
	frame, err := LoadRegionBGRA(path, "ppm", size, crop, nil)
	if err != nil {
		t.Fatal(err)
	}
	first := &frame.Pix[0]
	for _, region := range []image.Rectangle{crop, crop.Add(image.Pt(2, 3))} {
		next, err := LoadRegionBGRA(path, "ppm", size, region, frame)
		if err != nil || &next.Pix[0] != first || next.Bounds().Size() != crop.Size() {
			t.Fatalf("reuse failed: %v", err)
		}
		for y := range region.Dy() {
			for x := range region.Dx() {
				off := 4 * (y*region.Dx() + x)
				want := []byte{77, byte(region.Min.Y + y), byte(region.Min.X + x), 255}
				if !bytes.Equal(next.Pix[off:off+4], want) {
					t.Fatalf("wrong BGRA at %d,%d", x, y)
				}
			}
		}
	}
	small, err := LoadRegionBGRA(path, "ppm", size, image.Rect(0, 0, 2, 1), frame)
	if err != nil || &small.Pix[0] == first || len(small.Pix) != 8 {
		t.Fatalf("resize failed: %v", err)
	}
	if _, err := LoadRegionBGRA(path, "ppm", size.Add(image.Pt(1, 0)), crop, frame); err == nil {
		t.Fatal("accepted changed dimensions")
	}
	if err := os.Truncate(path, int64(len(data)-1)); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadRegionBGRA(path, "ppm", size, crop, frame); err == nil {
		t.Fatal("accepted truncated screen")
	}
}

func TestLoadRegionBGRAPNG(t *testing.T) {
	path := filepath.Join(t.TempDir(), "frame.png")
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.SetRGBA(2, 3, color.RGBA{15, 25, 35, 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	frame, err := LoadRegionBGRA(path, "png", img.Bounds().Size(), image.Rect(2, 3, 3, 4), nil)
	if err != nil || !bytes.Equal(frame.Pix, []byte{35, 25, 15, 255}) {
		t.Fatalf("PNG crop failed: %v", err)
	}
}
