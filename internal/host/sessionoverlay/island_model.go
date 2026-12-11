package sessionoverlay

import (
	"math"
	"strings"
)

// Anchor identifies one of the six magnetic edge anchor points inside the VM
// client area. Expansion direction adapts automatically to the active anchor.
type Anchor uint8

const (
	AnchorTopRight Anchor = iota
	AnchorTopCenter
	AnchorTopLeft
	AnchorBottomRight
	AnchorBottomCenter
	AnchorBottomLeft
)

var allAnchors = [6]Anchor{
	AnchorTopRight,
	AnchorTopCenter,
	AnchorTopLeft,
	AnchorBottomRight,
	AnchorBottomCenter,
	AnchorBottomLeft,
}

type rect2i struct {
	Left, Top, Right, Bottom int32
}

func (r rect2i) width() int32  { return r.Right - r.Left }
func (r rect2i) height() int32 { return r.Bottom - r.Top }

func (r rect2i) contains(x, y int32) bool {
	return r.Right > r.Left && r.Bottom > r.Top && x >= r.Left && x < r.Right && y >= r.Top && y < r.Bottom
}

type point2i struct {
	X, Y int32
}

type hitZone uint8

const (
	zoneNone hitZone = iota
	zoneInfo
	zoneToggle
	zoneStop
	zoneFold
)

type clickAction uint8

const (
	actionNone clickAction = iota
	actionToggle
	actionStop
)

func compactPrimaryText(st State) string {
	if s := strings.TrimSpace(st.StepText); s != "" {
		return s
	}
	return strings.TrimSpace(st.Title)
}

func scaleDP(dpi, px int32) int32 {
	if dpi < 96 {
		dpi = 96
	}
	return (px*dpi + 48) / 96
}

func scaleDPF(dpi int32, px float64) float64 {
	if dpi < 96 {
		dpi = 96
	}
	return px * float64(dpi) / 96.0
}

func clampInt32(v, lo, hi int32) int32 {
	if hi < lo {
		return lo
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func clamp01(v float64) float64 {
	if v <= 0 {
		return 0
	}
	if v >= 1 {
		return 1
	}
	return v
}

func lerpFloat(a, b, t float64) float64 {
	return a + (b-a)*t
}

func lerpInt32(a, b int32, t float64) int32 {
	return int32(math.Round(lerpFloat(float64(a), float64(b), t)))
}

// easeSpring evaluates cubic-bezier(0.32, 0.72, 0, 1), matching tokens.css --ease-spring.
func easeSpring(t float64) float64 {
	t = clamp01(t)
	if t == 0 || t == 1 {
		return t
	}
	const (
		x1, y1 = 0.32, 0.72
		x2, y2 = 0.0, 1.0
	)
	bezierX := func(u float64) float64 {
		inv := 1 - u
		return 3*inv*inv*u*x1 + 3*inv*u*u*x2 + u*u*u
	}
	bezierDX := func(u float64) float64 {
		inv := 1 - u
		return 3*inv*inv*x1 + 6*inv*u*(x2-x1) + 3*u*u*(1-x2)
	}
	bezierY := func(u float64) float64 {
		inv := 1 - u
		return 3*inv*inv*u*y1 + 3*inv*u*u*y2 + u*u*u
	}
	u := t
	lo, hi := 0.0, 1.0
	for range 6 {
		x := bezierX(u) - t
		if math.Abs(x) < 1e-5 {
			break
		}
		if x < 0 {
			lo = u
		} else {
			hi = u
		}
		dx := bezierDX(u)
		if math.Abs(dx) > 1e-5 {
			next := u - x/dx
			if next > lo && next < hi {
				u = next
				continue
			}
		}
		u = (lo + hi) * 0.5
	}
	return clamp01(bezierY(u))
}

// shadowGutters returns the transparent padding around the pill inside the
// layered canvas so the soft outer drop shadow never clips.
func shadowGutters(dpi int32) (padX, padTop, padBottom int32) {
	return scaleDP(dpi, 16), scaleDP(dpi, 10), scaleDP(dpi, 22)
}

// anchorOrigin computes the pill top-left corner inside the VM client rect for
// the given magnetic anchor and current pill dimensions.
func anchorOrigin(anchor Anchor, clientW, clientH, pillW, pillH, dpi int32) point2i {
	marginX := scaleDP(dpi, 16)
	marginTop := scaleDP(dpi, 36) // below macOS menu bar
	marginBottom := scaleDP(dpi, 16)

	var x, y int32
	switch anchor {
	case AnchorTopLeft, AnchorBottomLeft:
		x = marginX
	case AnchorTopCenter, AnchorBottomCenter:
		x = (clientW - pillW) / 2
	default: // AnchorTopRight, AnchorBottomRight
		x = clientW - pillW - marginX
	}

	switch anchor {
	case AnchorBottomLeft, AnchorBottomCenter, AnchorBottomRight:
		y = clientH - pillH - marginBottom
	default: // Top anchors
		y = marginTop
	}

	return point2i{
		X: clampInt32(x, 0, max(int32(0), clientW-pillW)),
		Y: clampInt32(y, 0, max(int32(0), clientH-pillH)),
	}
}

// nearestAnchor selects the closest of the six magnetic edge anchors to the
// current dragged pill position inside the VM client rect.
func nearestAnchor(pos point2i, clientW, clientH, pillW, pillH, dpi int32) Anchor {
	cx := float64(pos.X) + float64(pillW)*0.5
	cy := float64(pos.Y) + float64(pillH)*0.5

	best := AnchorTopRight
	bestDist := math.MaxFloat64
	for _, a := range allAnchors {
		target := anchorOrigin(a, clientW, clientH, pillW, pillH, dpi)
		tcx := float64(target.X) + float64(pillW)*0.5
		tcy := float64(target.Y) + float64(pillH)*0.5
		dx := cx - tcx
		dy := cy - tcy
		d2 := dx*dx + dy*dy
		if d2 < bestDist {
			bestDist = d2
			best = a
		}
	}
	return best
}

// islandLayout describes the physical pixel geometry of the Dynamic Island in
// pill-local coordinates (0..PillW, 0..PillH) at a given morph progress.
type islandLayout struct {
	DPI int32

	CompactW      int32
	CompactH      int32
	ExpandedW     int32
	ExpandedH     int32
	HasStep       bool
	HasStatus     bool
	StatusLineCnt int

	PillW      int32
	PillH      int32
	PillRadius float64

	// Canvas bounds including transparent shadow gutters.
	PadX      int32
	PadTop    int32
	PadBottom int32
	CanvasW   int32
	CanvasH   int32

	HasToggle bool

	// Compact mode element rects (pill-local).
	CompactDotCenter point2i
	CompactLockRect  rect2i
	CompactTitleRect rect2i
	CompactInfoRect  rect2i
	CompactToggleBtn rect2i
	CompactStopBtn   rect2i

	// Expanded mode element rects (pill-local).
	ExpandedDotCenter  point2i
	ExpandedTitleRect  rect2i
	ExpandedLockBadge  rect2i
	ExpandedFoldBtn    rect2i
	ExpandedStepRect   rect2i
	ExpandedStatusRect rect2i
	ExpandedToggleBtn  rect2i
	ExpandedStopBtn    rect2i
	ExpandedHeaderRect rect2i

	// Active hit-test rects for the current morph state.
	ActiveInfoRect   rect2i
	ActiveToggleRect rect2i
	ActiveStopRect   rect2i
	ActiveFoldRect   rect2i
	CompactAlpha     float64
	ExpandedAlpha    float64
	DotCenter        point2i
}

// computeIslandLayout derives DPI-scaled compact, expanded, and interpolated
// geometry for the island. titleMeasuredW and statusLines are optional text
// measurements from GDI (0 falls back to sensible defaults).
func computeIslandLayout(st State, dpi, clientW, titleMeasuredW int32, statusLines int, morph float64) islandLayout {
	if dpi < 96 {
		dpi = 96
	}
	hasStep := strings.TrimSpace(st.StepText) != ""
	hasStatus := strings.TrimSpace(st.StatusLine) != ""
	if hasStatus {
		if statusLines < 1 {
			statusLines = 1
		}
		if statusLines > 2 {
			statusLines = 2
		}
	} else {
		statusLines = 0
	}
	hasToggle := !st.Completed && (st.CanResume || st.CanPause)

	// Compact pill geometry (height = 40dp, 28x28dp quick circular buttons).
	compactH := scaleDP(dpi, 40)
	btnD := scaleDP(dpi, 28)
	btnGap := scaleDP(dpi, 6)
	btnPadRight := scaleDP(dpi, 6)
	dotPadLeft := scaleDP(dpi, 14)
	dotD := scaleDP(dpi, 7)
	dotGap := scaleDP(dpi, 8)
	lockW := int32(0)
	lockGap := int32(0)
	if st.InputLocked {
		lockW = scaleDP(dpi, 12)
		lockGap = scaleDP(dpi, 6)
	}
	buttonsW := btnD + btnPadRight
	if hasToggle {
		buttonsW += btnD + btnGap
	}
	titleW := titleMeasuredW
	if titleW <= 0 {
		titleW = scaleDP(dpi, 120)
	}
	titleW = clampInt32(titleW, scaleDP(dpi, 84), scaleDP(dpi, 176))
	compactW := dotPadLeft + dotD + dotGap + lockW + lockGap + titleW + scaleDP(dpi, 12) + buttonsW
	compactW = clampInt32(compactW, scaleDP(dpi, 224), scaleDP(dpi, 320))
	if clientW > 0 {
		maxW := max(scaleDP(dpi, 176), clientW-scaleDP(dpi, 16))
		if compactW > maxW {
			compactW = maxW
		}
	}

	// Expanded light macOS Tahoe card (336dp wide, sleek 14dp Swiss grid, 16dp radius).
	expandedW := scaleDP(dpi, 336)
	if clientW > 0 {
		maxW := max(scaleDP(dpi, 256), clientW-scaleDP(dpi, 16))
		if expandedW > maxW {
			expandedW = maxW
		}
	}
	padX := scaleDP(dpi, 14)
	padTop := scaleDP(dpi, 12)
	headerH := scaleDP(dpi, 20)
	stepH := scaleDP(dpi, 22)
	statusLineH := scaleDP(dpi, 18)
	btnH := scaleDP(dpi, 30)
	padBottom := scaleDP(dpi, 12)

	curY := padTop + headerH
	var stepRect rect2i
	if hasStep {
		curY += scaleDP(dpi, 7)
		stepRect = rect2i{
			Left:   padX,
			Top:    curY,
			Right:  expandedW - padX,
			Bottom: curY + stepH,
		}
		curY += stepH
	}
	var statusRect rect2i
	if hasStatus {
		if hasStep {
			curY += scaleDP(dpi, 3)
		} else {
			curY += scaleDP(dpi, 6)
		}
		statusH := statusLineH * int32(statusLines)
		statusRect = rect2i{
			Left:   padX,
			Top:    curY,
			Right:  expandedW - padX,
			Bottom: curY + statusH,
		}
		curY += statusH
	}
	curY += scaleDP(dpi, 12)
	expBtnTop := curY
	expBtnBottom := expBtnTop + btnH
	expandedH := expBtnBottom + padBottom

	t := easeSpring(morph)
	pillW := lerpInt32(compactW, expandedW, t)
	pillH := lerpInt32(compactH, expandedH, t)
	compactRadius := float64(compactH) * 0.5
	expandedRadius := scaleDPF(dpi, 16)
	pillRadius := lerpFloat(compactRadius, expandedRadius, t)
	maxRadius := math.Min(float64(pillW), float64(pillH)) * 0.5
	if pillRadius > maxRadius {
		pillRadius = maxRadius
	}

	padShadowX, padShadowTop, padShadowBottom := shadowGutters(dpi)

	l := islandLayout{
		DPI:           dpi,
		CompactW:      compactW,
		CompactH:      compactH,
		ExpandedW:     expandedW,
		ExpandedH:     expandedH,
		HasStep:       hasStep,
		HasStatus:     hasStatus,
		StatusLineCnt: statusLines,
		PillW:         pillW,
		PillH:         pillH,
		PillRadius:    pillRadius,
		PadX:          padShadowX,
		PadTop:        padShadowTop,
		PadBottom:     padShadowBottom,
		CanvasW:       pillW + padShadowX*2,
		CanvasH:       pillH + padShadowTop + padShadowBottom,
		HasToggle:     hasToggle,
	}

	// Compact element rects.
	btnTop := (compactH - btnD) / 2
	l.CompactStopBtn = rect2i{
		Left:   compactW - btnPadRight - btnD,
		Top:    btnTop,
		Right:  compactW - btnPadRight,
		Bottom: btnTop + btnD,
	}
	buttonsLeft := l.CompactStopBtn.Left
	if hasToggle {
		l.CompactToggleBtn = rect2i{
			Left:   l.CompactStopBtn.Left - btnGap - btnD,
			Top:    btnTop,
			Right:  l.CompactStopBtn.Left - btnGap,
			Bottom: btnTop + btnD,
		}
		buttonsLeft = l.CompactToggleBtn.Left
	}
	l.CompactDotCenter = point2i{
		X: dotPadLeft + dotD/2,
		Y: compactH / 2,
	}
	curX := dotPadLeft + dotD + dotGap
	if st.InputLocked {
		lockH := scaleDP(dpi, 12)
		l.CompactLockRect = rect2i{
			Left:   curX,
			Top:    (compactH - lockH) / 2,
			Right:  curX + lockW,
			Bottom: (compactH + lockH) / 2,
		}
		curX += lockW + lockGap
	}
	l.CompactTitleRect = rect2i{
		Left:   curX,
		Top:    0,
		Right:  max(curX, buttonsLeft-scaleDP(dpi, 8)),
		Bottom: compactH,
	}
	l.CompactInfoRect = rect2i{
		Left:   0,
		Top:    0,
		Right:  max(int32(0), buttonsLeft-scaleDP(dpi, 3)),
		Bottom: compactH,
	}

	// Expanded element rects.
	l.ExpandedDotCenter = point2i{
		X: padX + dotD/2,
		Y: padTop + headerH/2,
	}
	foldD := scaleDP(dpi, 22)
	l.ExpandedFoldBtn = rect2i{
		Left:   expandedW - padX - foldD,
		Top:    padTop + (headerH-foldD)/2,
		Right:  expandedW - padX,
		Bottom: padTop + (headerH+foldD)/2,
	}
	titleRight := l.ExpandedFoldBtn.Left - scaleDP(dpi, 6)
	if st.InputLocked {
		lockW := scaleDP(dpi, 15)
		lockH := scaleDP(dpi, 18)
		l.ExpandedLockBadge = rect2i{
			Left:   l.ExpandedFoldBtn.Left - scaleDP(dpi, 5) - lockW,
			Top:    padTop + (headerH-lockH)/2,
			Right:  l.ExpandedFoldBtn.Left - scaleDP(dpi, 5),
			Bottom: padTop + (headerH+lockH)/2,
		}
		titleRight = l.ExpandedLockBadge.Left - scaleDP(dpi, 6)
	}
	l.ExpandedTitleRect = rect2i{
		Left:   padX + dotD + scaleDP(dpi, 7),
		Top:    padTop,
		Right:  max(padX+dotD+scaleDP(dpi, 7), titleRight),
		Bottom: padTop + headerH,
	}
	l.ExpandedStepRect = stepRect
	l.ExpandedStatusRect = statusRect
	innerW := expandedW - padX*2
	if hasToggle {
		gap := scaleDP(dpi, 8)
		halfW := (innerW - gap) / 2
		l.ExpandedToggleBtn = rect2i{
			Left:   padX,
			Top:    expBtnTop,
			Right:  padX + halfW,
			Bottom: expBtnBottom,
		}
		l.ExpandedStopBtn = rect2i{
			Left:   padX + halfW + gap,
			Top:    expBtnTop,
			Right:  expandedW - padX,
			Bottom: expBtnBottom,
		}
	} else {
		l.ExpandedStopBtn = rect2i{
			Left:   padX,
			Top:    expBtnTop,
			Right:  expandedW - padX,
			Bottom: expBtnBottom,
		}
	}
	l.ExpandedHeaderRect = rect2i{
		Left:   0,
		Top:    0,
		Right:  expandedW,
		Bottom: expBtnTop - scaleDP(dpi, 4),
	}

	// Cross-fade content alpha & continuous dot trajectory.
	l.CompactAlpha = clamp01(1.0 - morph/0.35)
	l.ExpandedAlpha = clamp01((morph - 0.42) / 0.58)
	l.DotCenter = point2i{
		X: lerpInt32(l.CompactDotCenter.X, l.ExpandedDotCenter.X, t),
		Y: lerpInt32(l.CompactDotCenter.Y, l.ExpandedDotCenter.Y, t),
	}

	// Active hit rects follow whichever mode currently dominates visually.
	if morph < 0.5 {
		l.ActiveInfoRect = l.CompactInfoRect
		l.ActiveToggleRect = l.CompactToggleBtn
		l.ActiveStopRect = l.CompactStopBtn
	} else {
		l.ActiveInfoRect = l.ExpandedHeaderRect
		l.ActiveToggleRect = l.ExpandedToggleBtn
		l.ActiveStopRect = l.ExpandedStopBtn
		l.ActiveFoldRect = l.ExpandedFoldBtn
	}
	return l
}

func (l islandLayout) hitTestPill(localX, localY int32) hitZone {
	if localX < 0 || localY < 0 || localX >= l.PillW || localY >= l.PillH {
		return zoneNone
	}
	if l.ActiveFoldRect.contains(localX, localY) {
		return zoneFold
	}
	if l.HasToggle && l.ActiveToggleRect.contains(localX, localY) {
		return zoneToggle
	}
	if l.ActiveStopRect.contains(localX, localY) {
		return zoneStop
	}
	if l.ActiveInfoRect.contains(localX, localY) {
		return zoneInfo
	}
	return zoneInfo
}
