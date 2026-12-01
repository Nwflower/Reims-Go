package thumb

import (
	"bufio"
	"fmt"
	"image"
	"image/color"
	"io"
	"os"
)

// LoadPreview box-filters a screendump to at most maxWidth pixels wide.
// PPM is the live capture format. Read one scanline at a time so a preview
// never needs a full-resolution frame in the Go heap.
func LoadPreview(path, format string, maxWidth int) (image.Image, error) {
	if maxWidth < 1 {
		return nil, fmt.Errorf("invalid preview width %d", maxWidth)
	}
	if format == "png" {
		img, err := Load(path, format)
		if err != nil {
			return nil, err
		}
		return Scale(img, maxWidth), nil
	}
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
	w, h := size.X, size.Y
	dw := min(w, maxWidth)
	dh := max(1, h*dw/w)
	img := image.NewRGBA(image.Rect(0, 0, dw, dh))
	row := make([]byte, w*3)
	sums := make([][3]uint64, dw)
	for y := 0; y < dh; y++ {
		y0, y1 := y*h/dh, (y+1)*h/dh
		clear(sums)
		for sy := y0; sy < y1; sy++ {
			if _, err := io.ReadFull(r, row); err != nil {
				return nil, fmt.Errorf("ppm: %w", err)
			}
			for x := range sums {
				block := row[3*(x*w/dw) : 3*((x+1)*w/dw)]
				var red, green, blue uint32
				for i := 0; i < len(block); i += 3 {
					red += uint32(block[i])
					green += uint32(block[i+1])
					blue += uint32(block[i+2])
				}
				sums[x][0] += uint64(red)
				sums[x][1] += uint64(green)
				sums[x][2] += uint64(blue)
			}
		}
		for x, sum := range sums {
			pixels := uint64(((x+1)*w/dw - x*w/dw) * (y1 - y0))
			img.SetRGBA(x, y, color.RGBA{uint8(sum[0] / pixels), uint8(sum[1] / pixels), uint8(sum[2] / pixels), 255})
		}
	}
	return img, nil
}
