package thumb

import (
	"bufio"
	"fmt"
	"image"
	"image/color"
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

// LoadRegionFrame decodes an optional source-pixel region of a PPM or PNG
// screendump without loading the entire frame into heap for PPM inputs.
// When maxEdge > 0 and either output dimension exceeds maxEdge, the output is
// box-filtered down proportionally; when maxEdge == 0, the crop stays 1:1.
func LoadRegionFrame(path, format string, region *image.Rectangle, maxEdge int) (image.Image, image.Rectangle, bool, error) {
	if maxEdge < 0 {
		return nil, image.Rectangle{}, false, fmt.Errorf("invalid max_edge %d", maxEdge)
	}
	if format == "png" {
		src, err := Load(path, format)
		if err != nil {
			return nil, image.Rectangle{}, false, err
		}
		sb := src.Bounds()
		crop := sb
		if region != nil {
			crop = region.Add(sb.Min).Intersect(sb)
			if crop.Empty() {
				return nil, image.Rectangle{}, false, fmt.Errorf("region %v is outside frame %dx%d", *region, sb.Dx(), sb.Dy())
			}
		}
		cropped := cropImage(src, crop)
		blank := Blank(cropped)
		var out image.Image = cropped
		if maxEdge > 0 {
			out = scaleMaxEdge(cropped, maxEdge)
		}
		return out, crop.Sub(sb.Min), blank, nil
	}
	if format != "ppm" {
		return nil, image.Rectangle{}, false, fmt.Errorf("unsupported screendump format %q", format)
	}

	f, err := os.Open(path)
	if err != nil {
		return nil, image.Rectangle{}, false, err
	}
	defer f.Close()
	r := bufio.NewReader(f)
	size, err := ppmSize(r)
	if err != nil {
		return nil, image.Rectangle{}, false, err
	}
	full := image.Rect(0, 0, size.X, size.Y)
	crop := full
	if region != nil {
		crop = region.Intersect(full)
		if crop.Empty() {
			return nil, image.Rectangle{}, false, fmt.Errorf("region %v is outside frame %dx%d", *region, size.X, size.Y)
		}
	}
	cw, ch := crop.Dx(), crop.Dy()
	dw, dh := cw, ch
	if maxEdge > 0 && (cw > maxEdge || ch > maxEdge) {
		if cw >= ch {
			dw = maxEdge
			dh = max(1, ch*dw/cw)
		} else {
			dh = maxEdge
			dw = max(1, cw*dh/ch)
		}
	}

	rowBytes := int64(size.X) * 3
	if crop.Min.Y > 0 {
		if _, err := io.CopyN(io.Discard, r, int64(crop.Min.Y)*rowBytes); err != nil {
			return nil, image.Rectangle{}, false, fmt.Errorf("ppm skip: %w", err)
		}
	}

	img := image.NewRGBA(image.Rect(0, 0, dw, dh))
	row := make([]byte, size.X*3)
	stepX := max(1, cw/64)
	stepY := max(1, ch/32)
	var samples blankSamples

	if dw == cw && dh == ch {
		for y := 0; y < ch; y++ {
			if _, err := io.ReadFull(r, row); err != nil {
				return nil, image.Rectangle{}, false, fmt.Errorf("ppm: %w", err)
			}
			drow := img.Pix[y*img.Stride:]
			for x := 0; x < cw; x++ {
				soff := (crop.Min.X + x) * 3
				red, green, blue := row[soff], row[soff+1], row[soff+2]
				if y%stepY == 0 && x%stepX == 0 {
					samples.add(red, green, blue)
				}
				doff := x * 4
				drow[doff], drow[doff+1], drow[doff+2], drow[doff+3] = red, green, blue, 255
			}
		}
		return img, crop, samples.blank(), nil
	}

	sums := make([][3]uint64, dw)
	for y := 0; y < dh; y++ {
		y0, y1 := y*ch/dh, (y+1)*ch/dh
		if y1 <= y0 {
			y1 = y0 + 1
		}
		clear(sums)
		for sy := y0; sy < y1; sy++ {
			if _, err := io.ReadFull(r, row); err != nil {
				return nil, image.Rectangle{}, false, fmt.Errorf("ppm: %w", err)
			}
			if sy%stepY == 0 {
				for x := 0; x < cw; x += stepX {
					soff := (crop.Min.X + x) * 3
					samples.add(row[soff], row[soff+1], row[soff+2])
				}
			}
			for x := range sums {
				x0 := crop.Min.X + x*cw/dw
				x1 := crop.Min.X + (x+1)*cw/dw
				if x1 <= x0 {
					x1 = x0 + 1
				}
				block := row[3*x0 : 3*x1]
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
			dx0 := x * cw / dw
			dx1 := (x + 1) * cw / dw
			if dx1 <= dx0 {
				dx1 = dx0 + 1
			}
			pixels := uint64((dx1 - dx0) * (y1 - y0))
			img.SetRGBA(x, y, color.RGBA{uint8(sum[0] / pixels), uint8(sum[1] / pixels), uint8(sum[2] / pixels), 255})
		}
	}
	return img, crop, samples.blank(), nil
}

func cropImage(src image.Image, rect image.Rectangle) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, rect.Dx(), rect.Dy()))
	for y := 0; y < rect.Dy(); y++ {
		for x := 0; x < rect.Dx(); x++ {
			r, g, b, a := src.At(rect.Min.X+x, rect.Min.Y+y).RGBA()
			dst.SetRGBA(x, y, color.RGBA{uint8(r >> 8), uint8(g >> 8), uint8(b >> 8), uint8(a >> 8)})
		}
	}
	return dst
}

func scaleMaxEdge(img *image.RGBA, maxEdge int) image.Image {
	b := img.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw <= maxEdge && sh <= maxEdge {
		return img
	}
	var dw, dh int
	if sw >= sh {
		dw = maxEdge
		dh = max(1, sh*dw/sw)
	} else {
		dh = maxEdge
		dw = max(1, sw*dh/sh)
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	scaleRGBA(dst, img, sw, sh, dw, dh)
	return dst
}
