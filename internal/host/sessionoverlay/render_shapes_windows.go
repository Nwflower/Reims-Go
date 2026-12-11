//go:build windows

package sessionoverlay

import (
	"math"

	"github.com/Nwflower/reims-go/pkg/winui"
)

// dibSurface wraps pkg/winui.DIBSurface with direct field mirrors used by
// island compositing and Direct2D DC binding.
type dibSurface struct {
	surf winui.DIBSurface
	hdc  uintptr
	bits []byte
	w, h int32
}

func (s *dibSurface) ensure(screenDC uintptr, w, h int32) bool {
	if !s.surf.Ensure(screenDC, w, h) {
		s.hdc = 0
		s.bits = nil
		s.w = 0
		s.h = 0
		return false
	}
	s.hdc = s.surf.HDC()
	s.bits = s.surf.Bits()
	s.w = s.surf.Width()
	s.h = s.surf.Height()
	return true
}

func (s *dibSurface) clear() {
	s.surf.Clear()
}

func (s *dibSurface) release() {
	s.surf.Release()
	s.hdc = 0
	s.bits = nil
	s.w = 0
	s.h = 0
}

// blendPixel composites straight (r,g,b,a) over premultiplied BGRA at (x, y).
func (s *dibSurface) blendPixel(x, y int, c rgba, a float64) {
	s.surf.BlendPixel(x, y, winui.Color{R: c.r, G: c.g, B: c.b}, a)
}

func clampByte(v float64) uint8 {
	return winui.ClampByte(v)
}

func roundedBoxSDF(px, py, cx, cy, hw, hh, r float64) float64 {
	return winui.RoundedBoxSDF(px, py, cx, cy, hw, hh, r)
}

func segmentSDF(px, py, ax, ay, bx, by float64) float64 {
	return winui.SegmentSDF(px, py, ax, ay, bx, by)
}

// paintIslandShell renders a crisp, fully opaque light macOS Tahoe floating
// card matching Reims-Go's main window & install guide palette (#FFFFFF ->
// #F8F9FB), with a delicate cool-slate layered elevation shadow, clean 1px
// hairline border, and warm amber pulse when the locked VM screen is clicked.
func (s *dibSurface) paintIslandShell(l islandLayout, paused bool, pulse float64) {
	px0 := float64(l.PadX)
	py0 := float64(l.PadTop)
	pw := float64(l.PillW)
	ph := float64(l.PillH)
	cx := px0 + pw*0.5
	cy := py0 + ph*0.5
	hw := pw * 0.5
	hh := ph * 0.5
	r := l.PillRadius

	dpiF := float64(l.DPI) / 96.0
	shadowBlur := 14.5 * dpiF
	shadowOffY := 5.8 * dpiF
	contactBlur := 3.2 * dpiF
	contactOffY := 1.2 * dpiF
	borderW := math.Max(1.0, 1.0*dpiF)

	// Pure white -> ultra-soft cool alabaster (matching tokens.css light surface).
	topCol := rgba{255, 255, 255} // #FFFFFF
	botCol := rgba{248, 249, 252} // #F8F9FC
	shadowCol := rgba{15, 23, 42} // --shadow-overlay slate tint
	rimBase := rgba{15, 23, 42}
	pulseCol := rgba{245, 158, 11} // crisp Apple Amber for light surface

	_ = paused

	flatX0 := int(math.Ceil(px0 + r + borderW + 2))
	flatX1 := int(math.Floor(px0 + pw - r - borderW - 2))
	flatY0 := int(math.Ceil(py0 + borderW + 2))
	flatY1 := int(math.Floor(py0 + ph - borderW - 2))

	w := int(s.w)
	h := int(s.h)
	for y := 0; y < h; y++ {
		fy := float64(y) + 0.5
		vNorm := clamp01((fy - py0) / math.Max(1, ph))
		rowOff := y * w * 4
		inFlatY := y >= flatY0 && y < flatY1

		baseR := lerpFloat(float64(topCol.r), float64(botCol.r), vNorm)
		baseG := lerpFloat(float64(topCol.g), float64(botCol.g), vNorm)
		baseB := lerpFloat(float64(topCol.b), float64(botCol.b), vNorm)
		if pulse > 0.005 {
			pf := 0.045 * pulse
			baseR = baseR*(1-pf) + float64(pulseCol.r)*pf
			baseG = baseG*(1-pf) + float64(pulseCol.g)*pf
			baseB = baseB*(1-pf) + float64(pulseCol.b)*pf
		}

		for x := 0; x < w; x++ {
			fx := float64(x) + 0.5
			if inFlatY && x >= flatX0 && x < flatX1 {
				off := rowOff + x*4
				s.bits[off] = clampByte(baseB)
				s.bits[off+1] = clampByte(baseG)
				s.bits[off+2] = clampByte(baseR)
				s.bits[off+3] = 255
				continue
			}

			d := roundedBoxSDF(fx, fy, cx, cy, hw, hh, r)

			// 1. Delicate layered cool-slate macOS elevation shadow (gap-free).
			var outR, outG, outB, outA float64
			if d > -1.5 {
				var shA float64
				ds := roundedBoxSDF(fx, fy-shadowOffY, cx, cy, hw, hh, r)
				if ds < shadowBlur {
					t := clamp01(1.0 - math.Max(0, ds)/shadowBlur)
					shA = 0.22 * t * t * t
				}
				dc := roundedBoxSDF(fx, fy-contactOffY, cx, cy, hw, hh, r)
				if dc < contactBlur {
					tc := clamp01(1.0 - math.Max(0, dc)/contactBlur)
					cA := 0.13 * tc * tc
					shA = cA + shA*(1.0-cA)
				}
				if shA > 0.001 {
					outR = float64(shadowCol.r) * shA
					outG = float64(shadowCol.g) * shA
					outB = float64(shadowCol.b) * shA
					outA = shA
				}
				if pulse > 0.005 && d >= -0.5 && d < 6.0*dpiF {
					tp := clamp01(1.0 - math.Max(0, d)/(6.0*dpiF))
					glowA := 0.34 * pulse * tp * tp
					inv := 1.0 - glowA
					outR = float64(pulseCol.r)*glowA + outR*inv
					outG = float64(pulseCol.g)*glowA + outG*inv
					outB = float64(pulseCol.b)*glowA + outB*inv
					outA = glowA + outA*inv
				}
			}

			// 2. Opaque pure-white card interior + crisp 1px subtle slate hairline border.
			outerCov := clamp01(0.5 - d)
			if outerCov > 0.001 {
				innerCov := clamp01(0.5 - (d + borderW))
				rimCov := clamp01(outerCov - innerCov)

				bodyA := outerCov
				invBody := 1.0 - bodyA
				outR = baseR*bodyA + outR*invBody
				outG = baseG*bodyA + outG*invBody
				outB = baseB*bodyA + outB*invBody
				outA = bodyA + outA*invBody

				if rimCov > 0.001 {
					rimAlpha := 0.095
					rimR, rimG, rimB := float64(rimBase.r), float64(rimBase.g), float64(rimBase.b)
					if pulse > 0.005 {
						mixP := clamp01(pulse * 0.92)
						rimR = lerpFloat(rimR, float64(pulseCol.r), mixP)
						rimG = lerpFloat(rimG, float64(pulseCol.g), mixP)
						rimB = lerpFloat(rimB, float64(pulseCol.b), mixP)
						rimAlpha = lerpFloat(rimAlpha, 0.72, mixP)
					}
					ra := rimAlpha * rimCov
					invR := 1.0 - ra
					outR = rimR*ra + outR*invR
					outG = rimG*ra + outG*invR
					outB = rimB*ra + outB*invR
					outA = ra + outA*invR
				}
			}

			if outA > 0.001 {
				aOut := clampByte(outA * 255.0)
				s.bits[rowOff+x*4] = min(aOut, clampByte(outB))
				s.bits[rowOff+x*4+1] = min(aOut, clampByte(outG))
				s.bits[rowOff+x*4+2] = min(aOut, clampByte(outR))
				s.bits[rowOff+x*4+3] = aOut
			}
		}
	}
}

// paintTactilePill draws a crisp, anti-aliased solid matte button or badge with
// vertical micro-gradient, 1px hairline border, and delicate top inner highlight.
func (s *dibSurface) paintTactilePill(r rect2i, radius float64, topFill, botFill rgba, fillA float64, border rgba, borderA float64, topHiA float64) {
	if r.width() <= 0 || r.height() <= 0 || (fillA <= 0.001 && borderA <= 0.001) {
		return
	}
	cx := float64(r.Left+r.Right) * 0.5
	cy := float64(r.Top+r.Bottom) * 0.5
	hw := float64(r.width()) * 0.5
	hh := float64(r.height()) * 0.5
	if radius > math.Min(hw, hh) {
		radius = math.Min(hw, hh)
	}
	x0 := max(0, int(r.Left)-1)
	y0 := max(0, int(r.Top)-1)
	x1 := min(int(s.w), int(r.Right)+1)
	y1 := min(int(s.h), int(r.Bottom)+1)

	for y := y0; y < y1; y++ {
		fy := float64(y) + 0.5
		vNorm := clamp01((fy - float64(r.Top)) / math.Max(1, float64(r.height())))
		curFill := rgba{
			r: clampByte(lerpFloat(float64(topFill.r), float64(botFill.r), vNorm)),
			g: clampByte(lerpFloat(float64(topFill.g), float64(botFill.g), vNorm)),
			b: clampByte(lerpFloat(float64(topFill.b), float64(botFill.b), vNorm)),
		}
		for x := x0; x < x1; x++ {
			fx := float64(x) + 0.5
			d := roundedBoxSDF(fx, fy, cx, cy, hw, hh, radius)
			cov := clamp01(0.5 - d)
			if cov <= 0.001 {
				continue
			}
			if fillA > 0.001 {
				s.blendPixel(x, y, curFill, fillA*cov)
				if topHiA > 0.001 && vNorm < 0.30 {
					boost := (1.0 - vNorm/0.30) * topHiA * cov
					s.blendPixel(x, y, rgba{255, 255, 255}, boost)
				}
			}
			if borderA > 0.001 {
				innerCov := clamp01(0.5 - (d + 1.0))
				rim := clamp01(cov - innerCov)
				if rim > 0.001 {
					s.blendPixel(x, y, border, clamp01(borderA)*rim)
				}
			}
		}
	}
}

// paintStatusDot draws the breathing Apple light-mode green (running) or warm
// amber (paused) indicator dot with a soft pastel halo.
func (s *dibSurface) paintStatusDot(center point2i, dpi int32, paused bool, breath float64) {
	col := rgba{40, 205, 65} // --status-running #28cd41
	if paused {
		col = rgba{255, 159, 10} // --status-busy #ff9f0a
	}
	coreR := scaleDPF(dpi, 3.4)
	haloR := scaleDPF(dpi, 7.2+2.0*breath)
	haloPeak := 0.14 + 0.14*breath
	if paused {
		haloR = scaleDPF(dpi, 7.6)
		haloPeak = 0.18
	}

	cx := float64(center.X)
	cy := float64(center.Y)
	rad := int(math.Ceil(haloR)) + 1
	x0 := max(0, int(math.Floor(cx))-rad)
	y0 := max(0, int(math.Floor(cy))-rad)
	x1 := min(int(s.w), int(math.Ceil(cx))+rad)
	y1 := min(int(s.h), int(math.Ceil(cy))+rad)

	for y := y0; y < y1; y++ {
		fy := float64(y) + 0.5
		for x := x0; x < x1; x++ {
			fx := float64(x) + 0.5
			dist := math.Hypot(fx-cx, fy-cy)
			if dist < haloR {
				ht := clamp01(1.0 - dist/haloR)
				s.blendPixel(x, y, col, haloPeak*ht*ht)
			}
			coreCov := clamp01(0.5 - (dist - coreR))
			if coreCov > 0.001 {
				// Subtle top-left specular gleam inside the dot for jewel-like depth.
				gleamDist := math.Hypot(fx-(cx-coreR*0.28), fy-(cy-coreR*0.28))
				gleam := clamp01(1.0-gleamDist/(coreR*0.85)) * 0.32
				c := rgba{
					r: clampByte(lerpFloat(float64(col.r), 255, gleam)),
					g: clampByte(lerpFloat(float64(col.g), 255, gleam)),
					b: clampByte(lerpFloat(float64(col.b), 255, gleam)),
				}
				s.blendPixel(x, y, c, coreCov)
			}
		}
	}
}

func (s *dibSurface) paintPauseIcon(cx, cy float64, dpi int32, col rgba, alpha float64) {
	if alpha <= 0.005 {
		return
	}
	barW := scaleDPF(dpi, 2.3)
	barH := scaleDPF(dpi, 9.2)
	gap := scaleDPF(dpi, 2.6)
	rad := barW * 0.45
	leftCX := cx - (gap+barW)*0.5
	rightCX := cx + (gap+barW)*0.5

	boundX := int(math.Ceil(gap*0.5+barW)) + 2
	boundY := int(math.Ceil(barH*0.5)) + 2
	x0 := max(0, int(math.Floor(cx))-boundX)
	y0 := max(0, int(math.Floor(cy))-boundY)
	x1 := min(int(s.w), int(math.Ceil(cx))+boundX)
	y1 := min(int(s.h), int(math.Ceil(cy))+boundY)
	for y := y0; y < y1; y++ {
		fy := float64(y) + 0.5
		for x := x0; x < x1; x++ {
			fx := float64(x) + 0.5
			d1 := roundedBoxSDF(fx, fy, leftCX, cy, barW*0.5, barH*0.5, rad)
			d2 := roundedBoxSDF(fx, fy, rightCX, cy, barW*0.5, barH*0.5, rad)
			cov := clamp01(0.5 - math.Min(d1, d2))
			if cov > 0.001 {
				s.blendPixel(x, y, col, cov*alpha)
			}
		}
	}
}

func (s *dibSurface) paintPlayIcon(cx, cy float64, dpi int32, col rgba, alpha float64) {
	if alpha <= 0.005 {
		return
	}
	// Optically shift right slightly so triangle center feels visually balanced.
	ocx := cx + scaleDPF(dpi, 0.7)
	sz := scaleDPF(dpi, 4.4)
	ax, ay := ocx-sz*0.85, cy-sz
	bx, by := ocx-sz*0.85, cy+sz
	tx, ty := ocx+sz*1.05, cy
	round := scaleDPF(dpi, 0.85)

	bound := int(math.Ceil(sz*1.6)) + 2
	x0 := max(0, int(math.Floor(ocx))-bound)
	y0 := max(0, int(math.Floor(cy))-bound)
	x1 := min(int(s.w), int(math.Ceil(ocx))+bound)
	y1 := min(int(s.h), int(math.Ceil(cy))+bound)

	// Signed distance to triangle (a, b, t) in counter-clockwise order.
	cross := func(px, py, x1, y1, x2, y2 float64) float64 {
		return (px-x2)*(y1-y2) - (x1-x2)*(py-y2)
	}
	for y := y0; y < y1; y++ {
		fy := float64(y) + 0.5
		for x := x0; x < x1; x++ {
			fx := float64(x) + 0.5
			d1 := segmentSDF(fx, fy, ax, ay, bx, by)
			d2 := segmentSDF(fx, fy, bx, by, tx, ty)
			d3 := segmentSDF(fx, fy, tx, ty, ax, ay)
			edgeD := math.Min(d1, math.Min(d2, d3))
			c1 := cross(fx, fy, ax, ay, bx, by)
			c2 := cross(fx, fy, bx, by, tx, ty)
			c3 := cross(fx, fy, tx, ty, ax, ay)
			inside := (c1 >= 0 && c2 >= 0 && c3 >= 0) || (c1 <= 0 && c2 <= 0 && c3 <= 0)
			sd := edgeD
			if inside {
				sd = -edgeD
			}
			cov := clamp01(0.5 - (sd - round))
			if cov > 0.001 {
				s.blendPixel(x, y, col, cov*alpha)
			}
		}
	}
}

// paintCompletedDot draws a steady Apple green circular badge with a crisp
// white checkmark when an automated session has completed and unlocked input.
func (s *dibSurface) paintCompletedDot(center point2i, dpi int32) {
	col := rgba{40, 205, 65} // --status-running #28cd41
	coreR := scaleDPF(dpi, 4.8)
	haloR := scaleDPF(dpi, 7.6)
	haloPeak := 0.14

	cx := float64(center.X)
	cy := float64(center.Y)
	rad := int(math.Ceil(haloR)) + 1
	x0 := max(0, int(math.Floor(cx))-rad)
	y0 := max(0, int(math.Floor(cy))-rad)
	x1 := min(int(s.w), int(math.Ceil(cx))+rad)
	y1 := min(int(s.h), int(math.Ceil(cy))+rad)

	ax, ay := cx-scaleDPF(dpi, 2.2), cy+scaleDPF(dpi, 0.1)
	bx, by := cx-scaleDPF(dpi, 0.5), cy+scaleDPF(dpi, 1.8)
	tx, ty := cx+scaleDPF(dpi, 2.4), cy-scaleDPF(dpi, 1.6)
	stroke := scaleDPF(dpi, 0.65)

	for y := y0; y < y1; y++ {
		fy := float64(y) + 0.5
		for x := x0; x < x1; x++ {
			fx := float64(x) + 0.5
			dist := math.Hypot(fx-cx, fy-cy)
			if dist < haloR {
				ht := clamp01(1.0 - dist/haloR)
				s.blendPixel(x, y, col, haloPeak*ht*ht)
			}
			coreCov := clamp01(0.5 - (dist - coreR))
			if coreCov > 0.001 {
				s.blendPixel(x, y, col, coreCov)
				d1 := segmentSDF(fx, fy, ax, ay, bx, by) - stroke
				d2 := segmentSDF(fx, fy, bx, by, tx, ty) - stroke
				chkCov := clamp01(0.5 - math.Min(d1, d2))
				if chkCov > 0.001 {
					s.blendPixel(x, y, rgba{255, 255, 255}, chkCov*coreCov)
				}
			}
		}
	}
}

func (s *dibSurface) paintCloseIcon(cx, cy float64, dpi int32, col rgba, alpha float64) {
	if alpha <= 0.005 {
		return
	}
	half := scaleDPF(dpi, 3.4)
	stroke := scaleDPF(dpi, 0.78)
	bound := int(math.Ceil(half+stroke)) + 2
	x0 := max(0, int(math.Floor(cx))-bound)
	y0 := max(0, int(math.Floor(cy))-bound)
	x1 := min(int(s.w), int(math.Ceil(cx))+bound)
	y1 := min(int(s.h), int(math.Ceil(cy))+bound)
	for y := y0; y < y1; y++ {
		fy := float64(y) + 0.5
		for x := x0; x < x1; x++ {
			fx := float64(x) + 0.5
			d1 := segmentSDF(fx, fy, cx-half, cy-half, cx+half, cy+half) - stroke
			d2 := segmentSDF(fx, fy, cx+half, cy-half, cx-half, cy+half) - stroke
			cov := clamp01(0.5 - math.Min(d1, d2))
			if cov > 0.001 {
				s.blendPixel(x, y, col, cov*alpha)
			}
		}
	}
}

func (s *dibSurface) paintStopIcon(cx, cy float64, dpi int32, col rgba, alpha float64) {
	if alpha <= 0.005 {
		return
	}
	half := scaleDPF(dpi, 3.8)
	rad := scaleDPF(dpi, 1.7)
	bound := int(math.Ceil(half)) + 2
	x0 := max(0, int(math.Floor(cx))-bound)
	y0 := max(0, int(math.Floor(cy))-bound)
	x1 := min(int(s.w), int(math.Ceil(cx))+bound)
	y1 := min(int(s.h), int(math.Ceil(cy))+bound)
	for y := y0; y < y1; y++ {
		fy := float64(y) + 0.5
		for x := x0; x < x1; x++ {
			fx := float64(x) + 0.5
			d := roundedBoxSDF(fx, fy, cx, cy, half, half, rad)
			cov := clamp01(0.5 - d)
			if cov > 0.001 {
				s.blendPixel(x, y, col, cov*alpha)
			}
		}
	}
}

func (s *dibSurface) paintLockIcon(cx, cy float64, dpi int32, col rgba, alpha float64) {
	if alpha <= 0.005 {
		return
	}
	bodyHW := scaleDPF(dpi, 4.0)
	bodyHH := scaleDPF(dpi, 3.0)
	bodyCY := cy + scaleDPF(dpi, 1.8)
	bodyR := scaleDPF(dpi, 1.2)

	shackleR := scaleDPF(dpi, 2.5)
	shackleCY := bodyCY - bodyHH - scaleDPF(dpi, 0.2)
	strokeHalf := scaleDPF(dpi, 0.65)

	bound := int(math.Ceil(scaleDPF(dpi, 7))) + 2
	x0 := max(0, int(math.Floor(cx))-bound)
	y0 := max(0, int(math.Floor(cy))-bound)
	x1 := min(int(s.w), int(math.Ceil(cx))+bound)
	y1 := min(int(s.h), int(math.Ceil(cy))+bound)
	for y := y0; y < y1; y++ {
		fy := float64(y) + 0.5
		for x := x0; x < x1; x++ {
			fx := float64(x) + 0.5
			dBody := roundedBoxSDF(fx, fy, cx, bodyCY, bodyHW, bodyHH, bodyR)
			// Shackle: upper semicircle + short vertical legs into lock body.
			var dShackle float64
			if fy <= shackleCY {
				dShackle = math.Abs(math.Hypot(fx-cx, fy-shackleCY)-shackleR) - strokeHalf
			} else {
				dL := segmentSDF(fx, fy, cx-shackleR, shackleCY, cx-shackleR, bodyCY-bodyHH+0.5) - strokeHalf
				dR := segmentSDF(fx, fy, cx+shackleR, shackleCY, cx+shackleR, bodyCY-bodyHH+0.5) - strokeHalf
				dShackle = math.Min(dL, dR)
			}
			cov := clamp01(0.5 - math.Min(dBody, dShackle))
			if cov > 0.001 {
				s.blendPixel(x, y, col, cov*alpha)
			}
		}
	}
}

func (s *dibSurface) paintFoldIcon(cx, cy float64, dpi int32, col rgba, alpha float64) {
	if alpha <= 0.005 {
		return
	}
	halfW := scaleDPF(dpi, 3.8)
	halfH := scaleDPF(dpi, 2.0)
	stroke := scaleDPF(dpi, 0.85)
	topY := cy - halfH
	botY := cy + halfH

	bound := int(math.Ceil(halfW+stroke)) + 2
	x0 := max(0, int(math.Floor(cx))-bound)
	y0 := max(0, int(math.Floor(cy))-bound)
	x1 := min(int(s.w), int(math.Ceil(cx))+bound)
	y1 := min(int(s.h), int(math.Ceil(cy))+bound)
	for y := y0; y < y1; y++ {
		fy := float64(y) + 0.5
		for x := x0; x < x1; x++ {
			fx := float64(x) + 0.5
			d1 := segmentSDF(fx, fy, cx-halfW, botY, cx, topY) - stroke
			d2 := segmentSDF(fx, fy, cx, topY, cx+halfW, botY) - stroke
			cov := clamp01(0.5 - math.Min(d1, d2))
			if cov > 0.001 {
				s.blendPixel(x, y, col, cov*alpha)
			}
		}
	}
}
