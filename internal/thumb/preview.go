package thumb

import (
	"bufio"
	"fmt"
	"image"
	"io"
	"os"
)

// LoadPreview box-filters a screendump and returns nil for a blank frame.
func LoadPreview(path, format string, maxWidth int) (image.Image, error) {
	img, blank, err := LoadPreviewFrame(path, format, maxWidth)
	if err != nil || blank {
		return nil, err
	}
	return img, nil
}

// LoadPreviewFrame box-filters a screendump and reports whether it is blank.
// Unlike LoadPreview it always returns the frame, so callers that observe the
// screen over time can treat a blank frame as a state instead of a failure.
// PPM is the live capture format. Read one scanline at a time so a preview
// never needs a full-resolution frame in the Go heap.
func LoadPreviewFrame(path, format string, maxWidth int) (image.Image, bool, error) {
	if maxWidth < 1 {
		return nil, false, fmt.Errorf("invalid preview width %d", maxWidth)
	}
	if format == "png" {
		img, err := Load(path, format)
		if err != nil {
			return nil, false, err
		}
		return Scale(img, maxWidth), Blank(img), nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 256*1024)
	size, err := ppmSize(r)
	if err != nil {
		return nil, false, err
	}
	w, h := size.X, size.Y
	dw := min(w, maxWidth)
	dh := max(1, h*dw/w)
	img := image.NewRGBA(image.Rect(0, 0, dw, dh))
	row := make([]byte, w*3)
	sums := make([][3]uint64, dw)
	step := max(1, w/64)
	var samples blankSamples
	for y := 0; y < dh; y++ {
		y0, y1 := y*h/dh, (y+1)*h/dh
		clear(sums)
		for sy := y0; sy < y1; sy++ {
			if _, err := io.ReadFull(r, row); err != nil {
				return nil, false, fmt.Errorf("ppm: %w", err)
			}
			if sy%step == 0 {
				for x := 0; x < w; x += step {
					samples.add(row[3*x], row[3*x+1], row[3*x+2])
				}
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
		rowOff := y * img.Stride
		for x, sum := range sums {
			pixels := uint64(((x+1)*w/dw - x*w/dw) * (y1 - y0))
			off := rowOff + x*4
			img.Pix[off] = uint8(sum[0] / pixels)
			img.Pix[off+1] = uint8(sum[1] / pixels)
			img.Pix[off+2] = uint8(sum[2] / pixels)
			img.Pix[off+3] = 255
		}
	}
	return img, samples.blank(), nil
}
