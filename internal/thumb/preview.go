package thumb

import (
	"bufio"
	"context"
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
	img, _, blank, err := LoadRegionFrame(path, format, nil, 0, maxWidth)
	return img, blank, err
}

// LoadRegionFrame decodes an optional source-pixel region of a PPM or PNG
// screendump without loading the entire frame into heap for PPM inputs.
// When maxEdge > 0 and either output dimension exceeds maxEdge, the output is
// box-filtered down proportionally; when maxEdge == 0, the crop stays 1:1.
func LoadRegionFrame(path, format string, region *image.Rectangle, maxEdge int, widthLimit ...int) (image.Image, image.Rectangle, bool, error) {
	options := Options{Region: region, MaxEdge: maxEdge}
	if len(widthLimit) > 0 {
		options.MaxWidth = widthLimit[0]
	}
	frame, err := ReadFrame(path, format, func(image.Point) Options { return options })
	return frame.Image, frame.Crop, frame.Blank, err
}

type Options struct {
	Err               error
	Context           context.Context
	Region            *image.Rectangle
	MaxEdge, MaxWidth int
}

type Frame struct {
	Source image.Point
	Crop   image.Rectangle
	Image  image.Image
	Blank  bool
}

// ReadFrame maps the requested region after decoding the header on the same
// open file. PPM needs only the requested output and one source scanline.
func ReadFrame(path, format string, choose func(image.Point) Options) (out Frame, err error) {
	var src image.Image
	var f *os.File
	var r *bufio.Reader
	switch format {
	case "png":
		src, err = Load(path, format)
		if err != nil {
			return out, err
		}
		out.Source = src.Bounds().Size()
	case "ppm":
		f, err = os.Open(path)
		if err != nil {
			return out, err
		}
		defer f.Close()
		r = bufio.NewReaderSize(f, 256<<10)
		out.Source, err = ppmFileSize(f, r)
		if err != nil {
			return out, err
		}
	default:
		return out, fmt.Errorf("unsupported screendump format %q", format)
	}
	options := choose(out.Source)
	if options.Err != nil {
		return out, options.Err
	}
	if options.MaxEdge < 0 {
		return out, fmt.Errorf("invalid max_edge %d", options.MaxEdge)
	}
	out.Crop = image.Rectangle{Max: out.Source}
	if options.Region != nil {
		out.Crop = options.Region.Intersect(out.Crop)
		if out.Crop.Empty() {
			return out, fmt.Errorf("region %v is outside frame %v", *options.Region, out.Source)
		}
	}
	if src != nil {
		crop := cropImage(src, out.Crop.Add(src.Bounds().Min))
		out.Blank = Blank(crop)
		out.Image = crop
		if options.MaxEdge > 0 {
			out.Image = scaleMaxEdge(crop, options.MaxEdge)
		} else if options.MaxWidth > 0 {
			out.Image = Scale(crop, options.MaxWidth)
		}
		return out, nil
	}
	if options.Context == nil {
		options.Context = context.Background()
	}
	out.Image, out.Blank, err = readCrop(f, r, out.Source, out.Crop, options)
	return out, err
}

func readCrop(f *os.File, r *bufio.Reader, size image.Point, crop image.Rectangle, options Options) (image.Image, bool, error) {
	maxEdge, maxWidth := options.MaxEdge, options.MaxWidth
	cw, ch := crop.Dx(), crop.Dy()
	if maxWidth > 0 && cw > maxWidth && maxEdge == 0 {
		// Width-only legacy previews also allow portrait screens.
		return readRows(options.Context, f, r, size, crop, maxWidth, max(1, ch*maxWidth/cw))
	}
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

	return readRows(options.Context, f, r, size, crop, dw, dh)
}

func readRows(ctx context.Context, f *os.File, r *bufio.Reader, size image.Point, crop image.Rectangle, dw, dh int) (image.Image, bool, error) {
	cw, ch := crop.Dx(), crop.Dy()
	rowBytes := int64(size.X) * 3
	if crop.Min.Y > 0 {
		if _, err := f.Seek(int64(crop.Min.Y)*rowBytes-int64(r.Buffered()), io.SeekCurrent); err != nil {
			return nil, false, fmt.Errorf("ppm skip: %w", err)
		}
		r.Reset(f)
	}

	img := image.NewRGBA(image.Rect(0, 0, dw, dh))
	row := make([]byte, size.X*3)
	stepX := max(1, cw/64)
	stepY := max(1, ch/32)
	var samples blankSamples

	if dw == cw && dh == ch {
		for y := 0; y < ch; y++ {
			if err := ctx.Err(); err != nil {
				return nil, false, err
			}
			if _, err := io.ReadFull(r, row); err != nil {
				return nil, false, fmt.Errorf("ppm: %w", err)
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
		return img, samples.blank(), nil
	}

	sums := make([][3]uint64, dw)
	for y := 0; y < dh; y++ {
		y0, y1 := y*ch/dh, (y+1)*ch/dh
		if y1 <= y0 {
			y1 = y0 + 1
		}
		clear(sums)
		for sy := y0; sy < y1; sy++ {
			if err := ctx.Err(); err != nil {
				return nil, false, err
			}
			if _, err := io.ReadFull(r, row); err != nil {
				return nil, false, fmt.Errorf("ppm: %w", err)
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
	return img, samples.blank(), nil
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
