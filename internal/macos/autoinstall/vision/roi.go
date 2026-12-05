package vision

import (
	"image"
	"image/color"
	"math"
)

// ResolveROI maps a named logical screen region to source framebuffer pixel
// coordinates, adapting proportionally to any resolution and HiDPI scaling.
func ResolveROI(name string, frameW, frameH int, anchor *image.Point) image.Rectangle {
	full := image.Rect(0, 0, frameW, frameH)
	if frameW <= 0 || frameH <= 0 {
		return image.Rectangle{}
	}
	pct := func(fx, fy, fw, fh float64) image.Rectangle {
		x0 := int(math.Round(fx * float64(frameW)))
		y0 := int(math.Round(fy * float64(frameH)))
		x1 := int(math.Round((fx + fw) * float64(frameW)))
		y1 := int(math.Round((fy + fh) * float64(frameH)))
		return image.Rect(x0, y0, x1, y1).Intersect(full)
	}
	switch name {
	case "menu_bar":
		h := min(56, max(28, int(math.Round(0.045*float64(frameH)))))
		return image.Rect(0, 0, frameW, h).Intersect(full)
	case "menu_dropdown":
		ax, ay := 80, 24
		if anchor != nil {
			ax = max(0, anchor.X-60)
			ay = max(18, anchor.Y)
		}
		w := max(360, int(math.Round(0.25*float64(frameW))))
		h := max(420, int(math.Round(0.45*float64(frameH))))
		return image.Rect(ax, ay, ax+w, ay+h).Intersect(full)
	case "title_band":
		return pct(0.12, 0.08, 0.76, 0.38)
	case "body":
		return pct(0.12, 0.26, 0.76, 0.54)
	case "action_bar":
		return pct(0.12, 0.74, 0.76, 0.24)
	case "login_band":
		return pct(0.28, 0.74, 0.44, 0.25)
	case "modal":
		return pct(0.20, 0.20, 0.60, 0.60)
	case "terminal":
		return pct(0.0, 0.03, 0.98, 0.94)
	default:
		return full
	}
}

// Crop extracts rect from img into a fresh 0-origin *image.RGBA.
func Crop(img image.Image, rect image.Rectangle) *image.RGBA {
	b := img.Bounds()
	clamped := rect.Add(b.Min).Intersect(b)
	if clamped.Empty() {
		return image.NewRGBA(image.Rect(0, 0, 1, 1))
	}
	w, h := clamped.Dx(), clamped.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	if src, ok := img.(*image.RGBA); ok {
		for y := 0; y < h; y++ {
			soff := (clamped.Min.Y+y-src.Rect.Min.Y)*src.Stride + (clamped.Min.X-src.Rect.Min.X)*4
			doff := y * dst.Stride
			copy(dst.Pix[doff:doff+w*4], src.Pix[soff:soff+w*4])
		}
		return dst
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			r, g, bl, a := img.At(clamped.Min.X+x, clamped.Min.Y+y).RGBA()
			dst.SetRGBA(x, y, color.RGBA{uint8(r >> 8), uint8(g >> 8), uint8(bl >> 8), uint8(a >> 8)})
		}
	}
	return dst
}

// Upscale2x enlarges img using pure-Go Catmull-Rom bicubic interpolation for
// crisp small-font OCR (e.g., 10pt macOS menu bars), capping the scale factor
// so neither output dimension exceeds maxDim (e.g. 2600px on Windows 10).
func Upscale2x(img image.Image, maxDim int) (*image.RGBA, float64) {
	b := img.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw <= 0 || sh <= 0 {
		return image.NewRGBA(image.Rect(0, 0, 1, 1)), 1
	}
	scale := 2.0
	if maxDim > 0 {
		maxEdge := float64(max(sw, sh))
		if maxEdge*scale > float64(maxDim) {
			scale = float64(maxDim) / maxEdge
		}
	}
	if scale >= 0.99 && scale <= 1.01 && (maxDim <= 0 || max(sw, sh) <= maxDim) {
		return Crop(img, image.Rect(0, 0, sw, sh)), 1.0
	}
	dw := max(1, int(math.Floor(float64(sw)*scale)))
	dh := max(1, int(math.Floor(float64(sh)*scale)))
	if maxDim > 0 {
		dw = min(dw, maxDim)
		dh = min(dh, maxDim)
	}
	actualScale := float64(dw) / float64(sw)
	src := Crop(img, image.Rect(0, 0, sw, sh))
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))

	clampInt := func(v, hi int) int {
		if v < 0 {
			return 0
		}
		if v >= hi {
			return hi - 1
		}
		return v
	}
	cubic := func(t float64) float64 {
		t = math.Abs(t)
		if t <= 1 {
			return 1.5*t*t*t - 2.5*t*t + 1
		}
		if t < 2 {
			return -0.5*t*t*t + 2.5*t*t - 4*t + 2
		}
		return 0
	}
	clampByte := func(v float64) uint8 {
		if v <= 0 {
			return 0
		}
		if v >= 255 {
			return 255
		}
		return uint8(v + 0.5)
	}

	invScaleX := float64(sw) / float64(dw)
	invScaleY := float64(sh) / float64(dh)
	for dy := 0; dy < dh; dy++ {
		sy := (float64(dy)+0.5)*invScaleY - 0.5
		iy := int(math.Floor(sy))
		fy := sy - float64(iy)
		var wy [4]float64
		var ys [4]int
		for j := 0; j < 4; j++ {
			ys[j] = clampInt(iy+j-1, sh)
			wy[j] = cubic(float64(j-1) - fy)
		}
		drow := dst.Pix[dy*dst.Stride:]
		for dx := 0; dx < dw; dx++ {
			sx := (float64(dx)+0.5)*invScaleX - 0.5
			ix := int(math.Floor(sx))
			fx := sx - float64(ix)
			var r, g, bl float64
			for j := 0; j < 4; j++ {
				srow := src.Pix[ys[j]*src.Stride:]
				wRow := wy[j]
				for i := 0; i < 4; i++ {
					w := wRow * cubic(float64(i-1)-fx)
					off := clampInt(ix+i-1, sw) * 4
					r += float64(srow[off+0]) * w
					g += float64(srow[off+1]) * w
					bl += float64(srow[off+2]) * w
				}
			}
			doff := dx * 4
			drow[doff+0] = clampByte(r)
			drow[doff+1] = clampByte(g)
			drow[doff+2] = clampByte(bl)
			drow[doff+3] = 255
		}
	}
	return dst, actualScale
}

// InvertAndStretch converts white-on-blue or light-on-dark buttons into crisp
// anti-aliased dark-on-white grayscale padded generously so Windows.Media.Ocr
// reads small primary buttons reliably. When maxDim > 0, the padded output is
// capped to maxDim so OCR engines with an image size limit never reject it.
func InvertAndStretch(img image.Image, maxDim int) *image.RGBA {
	const pad = 40
	upscaleCap := 2000
	if maxDim > 0 && maxDim-pad*2 < upscaleCap {
		upscaleCap = max(64, maxDim-pad*2)
	}
	src, _ := Upscale2x(img, upscaleCap)
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	// Trim 4px button border to avoid rounded edge artifacts affecting min/max luma.
	margin := 4
	if w <= margin*4 || h <= margin*4 {
		margin = 0
	}
	var minL, maxL uint8 = 255, 0
	luma := make([]uint8, w*h)
	for y := 0; y < h; y++ {
		row := src.Pix[y*src.Stride:]
		for x := 0; x < w; x++ {
			off := x * 4
			// Emphasize red channel where #007AFF background is ~0 and white text is ~255.
			l := uint8((500*int(row[off]) + 350*int(row[off+1]) + 150*int(row[off+2])) / 1000)
			luma[y*w+x] = l
			if x >= margin && x < w-margin && y >= margin && y < h-margin {
				if l < minL {
					minL = l
				}
				if l > maxL {
					maxL = l
				}
			}
		}
	}
	span := int(maxL) - int(minL)
	if span < 16 {
		span = 16
	}
	dst := image.NewRGBA(image.Rect(0, 0, w+pad*2, h+pad*2))
	for i := 0; i < len(dst.Pix); i += 4 {
		dst.Pix[i], dst.Pix[i+1], dst.Pix[i+2], dst.Pix[i+3] = 255, 255, 255, 255
	}
	for y := margin; y < h-margin; y++ {
		drow := dst.Pix[(y+pad)*dst.Stride:]
		for x := margin; x < w-margin; x++ {
			norm := (int(luma[y*w+x]) - int(minL)) * 255 / span
			if norm < 0 {
				norm = 0
			}
			if norm > 255 {
				norm = 255
			}
			inv := uint8(255 - norm)
			off := (x + pad) * 4
			drow[off], drow[off+1], drow[off+2], drow[off+3] = inv, inv, inv, 255
		}
	}
	return dst
}

const darkOCRPad = 24

// PrepareDarkTextForOCR detects dark-mode UI crops (such as macOS Recovery's
// dark menu bar and dropdowns) and converts light-on-dark glyphs into crisp,
// anti-aliased dark-on-white grayscale with white border padding so
// Windows.Media.Ocr reads small CJK and Latin text reliably. Light-mode crops
// are returned unchanged with pad=0.
func PrepareDarkTextForOCR(src *image.RGBA) (*image.RGBA, int) {
	if src == nil {
		return nil, 0
	}
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	if w <= 0 || h <= 0 {
		return src, 0
	}
	var sumL int64
	var samples int64
	var minL, maxL uint8 = 255, 0
	for y := 0; y < h; y += 2 {
		row := src.Pix[y*src.Stride:]
		for x := 0; x < w; x += 2 {
			off := x * 4
			l := uint8((299*int(row[off]) + 587*int(row[off+1]) + 114*int(row[off+2])) / 1000)
			sumL += int64(l)
			samples++
			if l < minL {
				minL = l
			}
			if l > maxL {
				maxL = l
			}
		}
	}
	if samples == 0 {
		return src, 0
	}
	avgL := int(sumL / samples)
	if avgL >= 120 {
		return src, 0
	}
	// Dark mode: lift dark background near avgL to pure white and stretch bright glyphs to black.
	floorL := avgL + 8
	if floorL < int(minL) {
		floorL = int(minL)
	}
	ceilL := int(maxL)
	if ceilL-floorL < 32 {
		floorL = int(minL)
		ceilL = max(floorL+32, int(maxL))
	}
	span := ceilL - floorL
	const pad = darkOCRPad
	dst := image.NewRGBA(image.Rect(0, 0, w+pad*2, h+pad*2))
	for i := 0; i < len(dst.Pix); i += 4 {
		dst.Pix[i], dst.Pix[i+1], dst.Pix[i+2], dst.Pix[i+3] = 255, 255, 255, 255
	}
	for y := 0; y < h; y++ {
		srow := src.Pix[y*src.Stride:]
		drow := dst.Pix[(y+pad)*dst.Stride:]
		for x := 0; x < w; x++ {
			soff := x * 4
			l := (299*int(srow[soff]) + 587*int(srow[soff+1]) + 114*int(srow[soff+2])) / 1000
			norm := (l - floorL) * 255 / span
			if norm < 0 {
				norm = 0
			}
			if norm > 255 {
				norm = 255
			}
			inv := uint8(255 - norm)
			doff := (x + pad) * 4
			drow[doff], drow[doff+1], drow[doff+2], drow[doff+3] = inv, inv, inv, 255
		}
	}
	return dst, pad
}
