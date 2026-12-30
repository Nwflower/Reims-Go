package thumb

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

func TestLoadRegionFrame2880x1620PPMMenuBarLossless(t *testing.T) {
	const w, h = 2880, 1620
	path := filepath.Join(t.TempDir(), "hidpi.ppm")
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "P6\n%d %d\n255\n", w, h)
	row := make([]byte, w*3)
	for y := 0; y < h; y++ {
		if y < 48 {
			// Menu bar with distinct colored markers so non-blank and pixel alignment are exact.
			for x := 0; x < w; x++ {
				if x >= 120 && x < 240 && y >= 10 && y < 34 {
					row[x*3], row[x*3+1], row[x*3+2] = 250, 250, 250
				} else {
					row[x*3], row[x*3+1], row[x*3+2] = 28, 30, 36
				}
			}
		} else {
			for x := 0; x < w; x++ {
				row[x*3], row[x*3+1], row[x*3+2] = 20, 90, 180
			}
		}
		buf.Write(row)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	region := image.Rect(0, 0, w, 48)
	img, crop, blank, err := LoadRegionFrame(path, "ppm", &region, 0)
	if err != nil {
		t.Fatalf("LoadRegionFrame: %v", err)
	}
	if blank {
		t.Fatal("menu bar crop should not be flagged blank")
	}
	if crop != region || img.Bounds().Dx() != w || img.Bounds().Dy() != 48 {
		t.Fatalf("crop=%v bounds=%v, want %v", crop, img.Bounds(), region)
	}
	r, g, b, _ := img.At(160, 20).RGBA()
	if uint8(r>>8) != 250 || uint8(g>>8) != 250 || uint8(b>>8) != 250 {
		t.Fatalf("pixel (160,20) = (%d,%d,%d), want (250,250,250)", r>>8, g>>8, b>>8)
	}
	pngBytes, err := PNGFast(img)
	if err != nil {
		t.Fatalf("PNG encode: %v", err)
	}
	decoded, err := png.Decode(bytes.NewReader(pngBytes))
	if err != nil || decoded.Bounds().Dx() != w || decoded.Bounds().Dy() != 48 {
		t.Fatalf("PNG decode failed: %v", err)
	}
}
