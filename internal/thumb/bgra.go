package thumb

import (
	"bufio"
	"fmt"
	"image"
	"image/png"
	"io"
	"os"
)

// BGRA is a tightly packed, top-down 32-bit DIB. The owner can recycle
// the storage after presentation, including the PPM scanline buffer.
type BGRA struct {
	Pix  []byte
	size image.Point
	rows []byte
}

func (b *BGRA) Bounds() image.Rectangle { return image.Rectangle{Max: b.size} }

// LoadRegionBGRA decodes only the requested PPM pixels, checking the source
// against the dimensions used to confirm the window. reuse must be exclusively
// owned by the caller and may be overwritten even on error.
func LoadRegionBGRA(path, format string, size image.Point, crop image.Rectangle, reuse *BGRA) (*BGRA, error) {
	if crop.Empty() || !crop.In(image.Rectangle{Max: size}) || size.X > 16384 || size.Y > 16384 {
		return nil, fmt.Errorf("invalid region %v for %v", crop, size)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r := bufio.NewReader(f)
	var src image.Image
	switch format {
	case "png":
		src, err = png.Decode(r)
		if err != nil {
			return nil, err
		}
		if src.Bounds().Size() != size {
			return nil, fmt.Errorf("png: frame size changed")
		}
	case "ppm":
		actual, err := ppmSize(r)
		if err != nil {
			return nil, err
		}
		if actual != size {
			return nil, fmt.Errorf("ppm: frame size changed")
		}
		// Account for header read-ahead. Reject even truncation below the crop,
		// without reading the discarded top and bottom of the screen.
		stride := size.X * 3
		start, err := f.Seek(int64(crop.Min.Y*stride-r.Buffered()), io.SeekCurrent)
		if err != nil {
			return nil, err
		}
		info, err := f.Stat()
		if err != nil {
			return nil, err
		}
		if info.Size() < start+int64((size.Y-crop.Min.Y)*stride) {
			return nil, io.ErrUnexpectedEOF
		}
	default:
		return nil, fmt.Errorf("unsupported screendump format %q", format)
	}
	if reuse == nil || reuse.size != crop.Size() {
		reuse = &BGRA{size: crop.Size(), Pix: make([]byte, crop.Dx()*crop.Dy()*4)}
	}
	dst := reuse.Pix
	if src != nil {
		for y := crop.Min.Y; y < crop.Max.Y; y++ {
			for x := crop.Min.X; x < crop.Max.X; x++ {
				red, green, blue, alpha := src.At(x, y).RGBA()
				dst[0], dst[1], dst[2], dst[3] = byte(blue>>8), byte(green>>8), byte(red>>8), byte(alpha>>8)
				dst = dst[4:]
			}
		}
		return reuse, nil
	}
	stride := size.X * 3
	if reuse.rows == nil {
		reuse.rows = make([]byte, 256<<10)
	}
	for left := crop.Dy(); left > 0; {
		count := min(left, len(reuse.rows)/stride)
		rows := reuse.rows[:count*stride]
		if _, err := io.ReadFull(f, rows); err != nil {
			return nil, fmt.Errorf("ppm: %w", err)
		}
		for len(rows) > 0 {
			row := rows[3*crop.Min.X : 3*crop.Max.X]
			for len(row) >= 3 {
				dst[0], dst[1], dst[2], dst[3] = row[2], row[1], row[0], 255
				dst = dst[4:]
				row = row[3:]
			}
			rows = rows[stride:]
		}
		left -= count
	}
	return reuse, nil
}
