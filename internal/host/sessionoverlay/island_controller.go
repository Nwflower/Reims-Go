package sessionoverlay

import (
	"math"
	"time"
)

const (
	morphDuration = 220 * time.Millisecond
	snapDuration  = 220 * time.Millisecond
	pulseDuration = 550 * time.Millisecond
	breathPeriod  = 2400 * time.Millisecond
)

// islandController owns the pure Dynamic Island interaction state machine,
// morph animation, drag-and-snap animation, breathing phase, and rim pulse.
// By default the island starts and stays expanded so the live step and action
// controls remain visible; the user can still manually collapse via the fold
// button and expand again by clicking the compact pill.
type islandController struct {
	anchor        Anchor
	reducedMotion bool

	hasState bool
	state    State

	expanded        bool
	manualCollapsed bool
	morph           float64
	morphFrom       float64
	morphTo         float64
	morphStart      time.Time

	hoverZone   hitZone
	pressedZone hitZone

	// Drag & magnetic snap state (coordinates are VM client-relative pill top-left).
	dragCandidate   bool
	dragging        bool
	dragStartScreen point2i
	dragStartPill   point2i
	dragPos         point2i

	snapping  bool
	snapFrom  point2i
	snapTo    point2i
	snapStart time.Time

	// Locked-screen click rim pulse.
	pulseStart time.Time
	breathBase time.Time
}

func newIslandController(now time.Time, reducedMotion bool) *islandController {
	return &islandController{
		anchor:        AnchorTopRight,
		reducedMotion: reducedMotion,
		expanded:      true,
		morph:         1,
		morphFrom:     1,
		morphTo:       1,
		breathBase:    now,
	}
}

func (c *islandController) isPaused() bool {
	return !c.state.Completed && c.state.CanResume
}

func (c *islandController) isCompleted() bool {
	return c.state.Completed
}

func (c *islandController) setExpanded(target bool, now time.Time) {
	if c.expanded == target && c.morphTo == boolToFloat(target) {
		return
	}
	c.expanded = target
	c.morphFrom = c.morph
	c.morphTo = boolToFloat(target)
	if c.reducedMotion {
		c.morph = c.morphTo
		c.morphStart = time.Time{}
		return
	}
	c.morphStart = now
}

func boolToFloat(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// onStateUpdate ingests a new session State. The island stays expanded by
// default; if the user manually folded it, entering paused state automatically
// re-expands it so Resume/Stop are immediately visible.
func (c *islandController) onStateUpdate(st State, now time.Time) {
	prev := c.state
	first := !c.hasState
	c.hasState = true
	c.state = st

	if first {
		c.manualCollapsed = false
		c.expanded = true
		c.morph = 1
		c.morphFrom = 1
		c.morphTo = 1
		c.morphStart = time.Time{}
		return
	}

	enteredPaused := !prev.CanResume && st.CanResume && !st.Completed
	enteredCompleted := !prev.Completed && st.Completed
	if enteredPaused || enteredCompleted {
		c.manualCollapsed = false
		c.setExpanded(true, now)
	}
}

// onLockedScreenClick is triggered when the user clicks the VM client area
// while InputLocked is true. It ensures the island is expanded and plays a
// soft rim pulse.
func (c *islandController) onLockedScreenClick(now time.Time) {
	c.manualCollapsed = false
	c.setExpanded(true, now)
	if !c.reducedMotion {
		c.pulseStart = now
	}
}

// currentPillOrigin returns the pill top-left position in VM client coordinates,
// accounting for active dragging and magnetic snap interpolation.
func (c *islandController) currentPillOrigin(clientW, clientH, pillW, pillH, dpi int32, now time.Time) point2i {
	if c.dragging {
		return point2i{
			X: clampInt32(c.dragPos.X, 0, max(int32(0), clientW-pillW)),
			Y: clampInt32(c.dragPos.Y, 0, max(int32(0), clientH-pillH)),
		}
	}
	target := anchorOrigin(c.anchor, clientW, clientH, pillW, pillH, dpi)
	if c.snapping && !c.reducedMotion {
		elapsed := now.Sub(c.snapStart)
		if elapsed >= snapDuration {
			c.snapping = false
			return target
		}
		t := easeSpring(float64(elapsed) / float64(snapDuration))
		return point2i{
			X: clampInt32(lerpInt32(c.snapFrom.X, target.X, t), 0, max(int32(0), clientW-pillW)),
			Y: clampInt32(lerpInt32(c.snapFrom.Y, target.Y, t), 0, max(int32(0), clientH-pillH)),
		}
	}
	return target
}

func (c *islandController) onPointerDown(screenPt point2i, pillLocal point2i, curPillOrigin point2i, layout islandLayout, now time.Time) {
	zone := layout.hitTestPill(pillLocal.X, pillLocal.Y)
	c.pressedZone = zone
	c.hoverZone = zone
	if zone == zoneInfo {
		c.dragCandidate = true
		c.dragging = false
		c.dragStartScreen = screenPt
		c.dragStartPill = curPillOrigin
		c.dragPos = curPillOrigin
	} else {
		c.dragCandidate = false
		c.dragging = false
	}
}

func (c *islandController) onPointerMove(screenPt point2i, pillLocal point2i, clientW, clientH int32, layout islandLayout, now time.Time) (hoverChanged bool, moved bool) {
	if c.dragCandidate && !c.dragging {
		thresh := scaleDP(layout.DPI, 5)
		dx := screenPt.X - c.dragStartScreen.X
		dy := screenPt.Y - c.dragStartScreen.Y
		if dx < 0 {
			dx = -dx
		}
		if dy < 0 {
			dy = -dy
		}
		if dx >= thresh || dy >= thresh {
			c.dragging = true
			c.snapping = false
			c.pressedZone = zoneNone
		}
	}
	if c.dragging {
		nextX := clampInt32(c.dragStartPill.X+(screenPt.X-c.dragStartScreen.X), 0, max(int32(0), clientW-layout.PillW))
		nextY := clampInt32(c.dragStartPill.Y+(screenPt.Y-c.dragStartScreen.Y), 0, max(int32(0), clientH-layout.PillH))
		if nextX != c.dragPos.X || nextY != c.dragPos.Y {
			c.dragPos = point2i{X: nextX, Y: nextY}
			return false, true
		}
		return false, false
	}

	zone := layout.hitTestPill(pillLocal.X, pillLocal.Y)
	hoverChanged = zone != c.hoverZone
	c.hoverZone = zone
	return hoverChanged, false
}

func (c *islandController) onPointerLeave(now time.Time) bool {
	changed := c.hoverZone != zoneNone
	c.hoverZone = zoneNone
	return changed
}

func (c *islandController) onPointerUp(pillLocal point2i, clientW, clientH int32, layout islandLayout, now time.Time) (act clickAction, snapped bool) {
	if c.dragging {
		c.dragging = false
		c.dragCandidate = false
		c.pressedZone = zoneNone
		targetAnchor := nearestAnchor(c.dragPos, clientW, clientH, layout.PillW, layout.PillH, layout.DPI)
		c.anchor = targetAnchor
		targetPos := anchorOrigin(targetAnchor, clientW, clientH, layout.PillW, layout.PillH, layout.DPI)
		if !c.reducedMotion && targetPos != c.dragPos {
			c.snapping = true
			c.snapFrom = c.dragPos
			c.snapTo = targetPos
			c.snapStart = now
		} else {
			c.snapping = false
		}
		return actionNone, true
	}

	pressed := c.pressedZone
	c.pressedZone = zoneNone
	c.dragCandidate = false

	zone := layout.hitTestPill(pillLocal.X, pillLocal.Y)
	if pressed == zoneToggle && zone == zoneToggle {
		return actionToggle, false
	}
	if pressed == zoneStop && zone == zoneStop {
		return actionStop, false
	}
	if pressed == zoneFold && zone == zoneFold {
		c.manualCollapsed = true
		c.setExpanded(false, now)
		return actionNone, false
	}
	if pressed == zoneInfo && zone == zoneInfo && !c.expanded {
		c.manualCollapsed = false
		c.setExpanded(true, now)
	}
	return actionNone, false
}

// pulseIntensity returns a smooth [0, 1] glow factor for the locked-screen
// click feedback pulse.
func (c *islandController) pulseIntensity(now time.Time) float64 {
	if c.pulseStart.IsZero() || c.reducedMotion {
		return 0
	}
	elapsed := now.Sub(c.pulseStart)
	if elapsed < 0 || elapsed >= pulseDuration {
		return 0
	}
	p := float64(elapsed) / float64(pulseDuration)
	if p < 0.22 {
		return p / 0.22
	}
	rem := 1.0 - (p-0.22)/0.78
	return rem * rem
}

// breathLevel returns a smooth [0, 1] luminance factor for the running dot halo.
func (c *islandController) breathLevel(now time.Time) float64 {
	if c.reducedMotion || c.isPaused() || c.isCompleted() {
		return 0.65
	}
	phase := float64(now.Sub(c.breathBase)%breathPeriod) / float64(breathPeriod)
	return 0.5 + 0.5*math.Sin(phase*2*math.Pi)
}

// tick advances active animations. It reports whether a repaint is needed and
// whether high-frequency (60fps) animation is currently active.
func (c *islandController) tick(now time.Time) (changed bool, highFreq bool) {
	// 1. Morph progress.
	if !c.morphStart.IsZero() {
		elapsed := now.Sub(c.morphStart)
		if elapsed >= morphDuration || c.reducedMotion {
			if c.morph != c.morphTo {
				c.morph = c.morphTo
				changed = true
			}
			c.morphStart = time.Time{}
		} else {
			p := clamp01(float64(elapsed) / float64(morphDuration))
			next := lerpFloat(c.morphFrom, c.morphTo, p)
			if math.Abs(next-c.morph) > 1e-4 {
				c.morph = next
				changed = true
			}
			highFreq = true
		}
	}

	// 2. Magnetic snap progress.
	if c.snapping {
		if now.Sub(c.snapStart) >= snapDuration || c.reducedMotion {
			c.snapping = false
			changed = true
		} else {
			changed = true
			highFreq = true
		}
	}

	// 3. Locked-screen rim pulse.
	if !c.pulseStart.IsZero() {
		if now.Sub(c.pulseStart) >= pulseDuration || c.reducedMotion {
			c.pulseStart = time.Time{}
			changed = true
		} else {
			changed = true
			highFreq = true
		}
	}

	return changed, highFreq
}
