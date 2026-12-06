package sessionoverlay

import (
	"testing"
	"time"
)

func TestAnchorOriginAndDirectionalExpansion(t *testing.T) {
	const (
		clientW = int32(1280)
		clientH = int32(800)
		dpi     = int32(96)
	)
	st := State{
		Title:      "AI 正在操作",
		StepBadge:  "当前步骤",
		StepText:   "步骤 1 · 进入恢复环境",
		StatusLine: "画面已锁定防干扰",
		CanPause:   true,
	}
	compact := computeIslandLayout(st, dpi, clientW, 110, 1, 0)
	expanded := computeIslandLayout(st, dpi, clientW, 110, 1, 1)

	if !expanded.HasStep || expanded.ExpandedStepRect.height() <= 0 {
		t.Fatalf("expected visible step strip in expanded layout, got %+v", expanded.ExpandedStepRect)
	}
	if expanded.ExpandedFoldBtn.width() <= 0 || expanded.ExpandedFoldBtn.height() <= 0 {
		t.Fatalf("expected fold button rect in expanded layout, got %+v", expanded.ExpandedFoldBtn)
	}

	// TopRight expands leftward and downward (right edge and top edge stay anchored).
	trC := anchorOrigin(AnchorTopRight, clientW, clientH, compact.PillW, compact.PillH, dpi)
	trE := anchorOrigin(AnchorTopRight, clientW, clientH, expanded.PillW, expanded.PillH, dpi)
	if trC.X+compact.PillW != trE.X+expanded.PillW {
		t.Fatalf("TopRight right edge drifted: compact=%d expanded=%d", trC.X+compact.PillW, trE.X+expanded.PillW)
	}
	if trC.Y != trE.Y {
		t.Fatalf("TopRight top edge drifted: compact=%d expanded=%d", trC.Y, trE.Y)
	}
	if trE.X >= trC.X {
		t.Fatalf("TopRight did not expand leftward: compact.X=%d expanded.X=%d", trC.X, trE.X)
	}

	// TopLeft expands rightward and downward.
	tlC := anchorOrigin(AnchorTopLeft, clientW, clientH, compact.PillW, compact.PillH, dpi)
	tlE := anchorOrigin(AnchorTopLeft, clientW, clientH, expanded.PillW, expanded.PillH, dpi)
	if tlC.X != tlE.X || tlC.Y != tlE.Y {
		t.Fatalf("TopLeft origin drifted: compact=%+v expanded=%+v", tlC, tlE)
	}

	// TopCenter expands symmetrically around center.
	tcC := anchorOrigin(AnchorTopCenter, clientW, clientH, compact.PillW, compact.PillH, dpi)
	tcE := anchorOrigin(AnchorTopCenter, clientW, clientH, expanded.PillW, expanded.PillH, dpi)
	centerDiff := (tcC.X + compact.PillW/2) - (tcE.X + expanded.PillW/2)
	if centerDiff < -1 || centerDiff > 1 {
		t.Fatalf("TopCenter not horizontally centered: compact=%+v expanded=%+v", tcC, tcE)
	}

	// BottomRight expands leftward and upward (right and bottom edges stay anchored).
	brC := anchorOrigin(AnchorBottomRight, clientW, clientH, compact.PillW, compact.PillH, dpi)
	brE := anchorOrigin(AnchorBottomRight, clientW, clientH, expanded.PillW, expanded.PillH, dpi)
	if brC.X+compact.PillW != brE.X+expanded.PillW || brC.Y+compact.PillH != brE.Y+expanded.PillH {
		t.Fatalf("BottomRight edge drifted: compact=%+v expanded=%+v", brC, brE)
	}
	if brE.Y >= brC.Y {
		t.Fatalf("BottomRight did not expand upward: compact.Y=%d expanded.Y=%d", brC.Y, brE.Y)
	}
}

func TestNearestAnchorSelection(t *testing.T) {
	const (
		clientW = int32(1280)
		clientH = int32(800)
		pillW   = int32(368)
		pillH   = int32(141)
		dpi     = int32(96)
	)
	cases := []struct {
		name string
		pos  point2i
		want Anchor
	}{
		{"top-left", point2i{40, 50}, AnchorTopLeft},
		{"top-center", point2i{460, 48}, AnchorTopCenter},
		{"top-right", point2i{880, 40}, AnchorTopRight},
		{"bottom-left", point2i{30, 620}, AnchorBottomLeft},
		{"bottom-center", point2i{460, 630}, AnchorBottomCenter},
		{"bottom-right", point2i{880, 630}, AnchorBottomRight},
	}
	for _, tc := range cases {
		if got := nearestAnchor(tc.pos, clientW, clientH, pillW, pillH, dpi); got != tc.want {
			t.Errorf("%s: nearestAnchor(%+v) = %v, want %v", tc.name, tc.pos, got, tc.want)
		}
	}
}

func TestCompactQuickButtonHitTargetsMeetMinimumSize(t *testing.T) {
	st := State{Title: "macOS Auto-Install", StepText: "Step 2 · Erase Disk", CanPause: true, InputLocked: true}
	if got := compactPrimaryText(st); got != "Step 2 · Erase Disk" {
		t.Fatalf("compactPrimaryText = %q, want StepText", got)
	}
	for _, dpi := range []int32{96, 120, 144, 192} {
		layout := computeIslandLayout(st, dpi, 1280, 120, 1, 0)
		minHit := scaleDP(dpi, 28)
		if layout.CompactToggleBtn.width() < minHit || layout.CompactToggleBtn.height() < minHit {
			t.Fatalf("dpi=%d: compact toggle button %+v smaller than %dx%d", dpi, layout.CompactToggleBtn, minHit, minHit)
		}
		if layout.CompactStopBtn.width() < minHit || layout.CompactStopBtn.height() < minHit {
			t.Fatalf("dpi=%d: compact stop button %+v smaller than %dx%d", dpi, layout.CompactStopBtn, minHit, minHit)
		}
		if layout.CompactInfoRect.Right >= layout.CompactToggleBtn.Left {
			t.Fatalf("dpi=%d: compact info zone overlaps quick toggle button: info=%+v toggle=%+v", dpi, layout.CompactInfoRect, layout.CompactToggleBtn)
		}
	}
}

func TestIslandDefaultsExpandedAndSupportsManualFoldAndUnfold(t *testing.T) {
	t0 := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	ctrl := newIslandController(t0, false)
	st := State{
		Title:       "AI 正在操作",
		StepBadge:   "当前步骤",
		StepText:    "步骤 1 · 进入恢复环境",
		StatusLine:  "画面已锁定防干扰",
		CanPause:    true,
		InputLocked: true,
	}
	ctrl.onStateUpdate(st, t0)
	if !ctrl.expanded || ctrl.morph != 1 {
		t.Fatalf("expected island to start expanded at morph=1, got expanded=%v morph=%v", ctrl.expanded, ctrl.morph)
	}

	// Idle and pointer leave must NOT auto-collapse the island.
	ctrl.onPointerLeave(t0.Add(time.Second))
	ctrl.tick(t0.Add(30 * time.Second))
	if !ctrl.expanded || ctrl.morph != 1 {
		t.Fatalf("default-expanded island must stay expanded over time, got expanded=%v morph=%v", ctrl.expanded, ctrl.morph)
	}

	// Clicking the expanded card body (outside fold/action buttons) must NOT accidentally fold.
	exp := computeIslandLayout(st, 96, 1280, 120, 1, 1)
	headerPt := point2i{40, 18}
	tClickBody := t0.Add(31 * time.Second)
	ctrl.onPointerDown(headerPt, headerPt, point2i{890, 36}, exp, tClickBody)
	ctrl.onPointerUp(headerPt, 1280, 800, exp, tClickBody.Add(30*time.Millisecond))
	if !ctrl.expanded {
		t.Fatal("clicking expanded body must not accidentally fold the island")
	}

	// Clicking the dedicated top-right fold button collapses into compact pill.
	foldPt := point2i{(exp.ExpandedFoldBtn.Left + exp.ExpandedFoldBtn.Right) / 2, (exp.ExpandedFoldBtn.Top + exp.ExpandedFoldBtn.Bottom) / 2}
	tFold := t0.Add(32 * time.Second)
	ctrl.onPointerDown(foldPt, foldPt, point2i{890, 36}, exp, tFold)
	ctrl.onPointerUp(foldPt, 1280, 800, exp, tFold.Add(30*time.Millisecond))
	if ctrl.expanded || !ctrl.manualCollapsed {
		t.Fatal("clicking fold button should collapse the island")
	}
	ctrl.tick(tFold.Add(morphDuration + 40*time.Millisecond))
	if ctrl.morph != 0 {
		t.Fatalf("morph after fold = %v, want 0", ctrl.morph)
	}

	// Routine running step updates respect manual fold while keeping compact pill updated.
	nextSt := st
	nextSt.StepText = "步骤 2 · 磁盘工具抹盘"
	ctrl.onStateUpdate(nextSt, tFold.Add(time.Second))
	if ctrl.expanded {
		t.Fatal("routine running update should respect manual fold")
	}

	// Clicking the compact pill info zone expands back to expanded mode.
	compact := computeIslandLayout(nextSt, 96, 1280, 120, 1, 0)
	infoPt := point2i{40, compact.CompactH / 2}
	tUnfold := tFold.Add(2 * time.Second)
	ctrl.onPointerDown(infoPt, infoPt, point2i{960, 36}, compact, tUnfold)
	ctrl.onPointerUp(infoPt, 1280, 800, compact, tUnfold.Add(30*time.Millisecond))
	if !ctrl.expanded || ctrl.manualCollapsed {
		t.Fatal("clicking compact pill info zone should expand the island")
	}

	// If manually folded again, transitioning into paused (CanResume=true) auto-expands.
	ctrl.manualCollapsed = true
	ctrl.setExpanded(false, tUnfold.Add(time.Second))
	pausedSt := nextSt
	pausedSt.CanPause = false
	pausedSt.CanResume = true
	ctrl.onStateUpdate(pausedSt, tUnfold.Add(2*time.Second))
	if !ctrl.expanded {
		t.Fatal("entering paused state should re-expand a manually folded island")
	}
}

func TestLockedScreenClickExpandsAndPulses(t *testing.T) {
	t0 := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	ctrl := newIslandController(t0, false)
	st := State{Title: "AI 控制中", StepText: "步骤 1 · 进入恢复环境", StatusLine: "画面已锁定防干扰", CanPause: true, InputLocked: true}
	ctrl.onStateUpdate(st, t0)

	// Manually fold first, then click the locked VM screen -> re-expands + pulses.
	ctrl.manualCollapsed = true
	ctrl.setExpanded(false, t0.Add(time.Second))
	ctrl.tick(t0.Add(time.Second + morphDuration + 20*time.Millisecond))
	if ctrl.expanded {
		t.Fatal("expected island to be folded before locked-screen click")
	}

	tClick := t0.Add(3 * time.Second)
	ctrl.onLockedScreenClick(tClick)
	if !ctrl.expanded {
		t.Fatal("expected locked-screen click to expand island")
	}
	if p := ctrl.pulseIntensity(tClick.Add(100 * time.Millisecond)); p <= 0.5 {
		t.Fatalf("expected strong rim pulse after locked-screen click, got %v", p)
	}
	if p := ctrl.pulseIntensity(tClick.Add(pulseDuration + time.Millisecond)); p != 0 {
		t.Fatalf("expected rim pulse to decay to 0, got %v", p)
	}
}

func TestDragBeyondThresholdSnapsToNearestAnchorWithoutTriggeringClick(t *testing.T) {
	t0 := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	ctrl := newIslandController(t0, false)
	st := State{Title: "AI 控制中", StepText: "步骤 2 · 磁盘工具抹盘", CanPause: true}
	ctrl.onStateUpdate(st, t0)

	layout := computeIslandLayout(st, 96, 1280, 120, 1, 1)
	startOrigin := anchorOrigin(AnchorTopRight, 1280, 800, layout.PillW, layout.PillH, 96)
	infoPt := point2i{40, 18}

	// Drag expanded card from TopRight all the way to BottomLeft.
	tDrag := t0.Add(time.Second)
	ctrl.onPointerDown(point2i{1000, 54}, infoPt, startOrigin, layout, tDrag)
	_, moved := ctrl.onPointerMove(point2i{40, 640}, infoPt, 1280, 800, layout, tDrag.Add(30*time.Millisecond))
	if !moved || !ctrl.dragging {
		t.Fatal("expected pointer movement past threshold to start dragging")
	}
	act, snapped := ctrl.onPointerUp(infoPt, 1280, 800, layout, tDrag.Add(60*time.Millisecond))
	if act != actionNone {
		t.Fatalf("drag release must not trigger button action, got %v", act)
	}
	if !snapped || ctrl.anchor != AnchorBottomLeft {
		t.Fatalf("expected snap to AnchorBottomLeft, got snapped=%v anchor=%v", snapped, ctrl.anchor)
	}
	if !ctrl.expanded {
		t.Fatal("drag release on expanded island must preserve expanded state")
	}
}

func TestIslandCompletedStateAutoExpandsUnlocksAndHasCloseOnly(t *testing.T) {
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	ctrl := newIslandController(t0, false)
	running := State{
		Title:       "AI 正在操作",
		StepText:    "步骤 3 · 等待系统安装",
		StatusLine:  "画面已锁定防干扰",
		CanPause:    true,
		InputLocked: true,
	}
	ctrl.onStateUpdate(running, t0)

	// Manually collapse during run.
	ctrl.manualCollapsed = true
	ctrl.setExpanded(false, t0.Add(time.Second))
	ctrl.tick(t0.Add(time.Second + morphDuration + 20*time.Millisecond))
	if ctrl.expanded {
		t.Fatal("expected island to be collapsed before completion")
	}

	// Transitioning to Completed must auto-expand, remove Pause/Resume toggle, and stop breathing.
	done := State{
		Title:       "macOS 自动装机助手",
		StepText:    "已完成",
		StatusLine:  "已完成恢复模式安装并进入 macOS，画面输入已解锁",
		Completed:   true,
		CloseLabel:  "关闭",
		InputLocked: false,
	}
	ctrl.onStateUpdate(done, t0.Add(2*time.Second))
	if !ctrl.expanded || ctrl.manualCollapsed {
		t.Fatal("entering Completed state must auto-expand a manually folded island")
	}
	if !ctrl.isCompleted() || ctrl.isPaused() {
		t.Fatalf("expected completed=true paused=false, got completed=%v paused=%v", ctrl.isCompleted(), ctrl.isPaused())
	}
	if got := ctrl.breathLevel(t0.Add(3 * time.Second)); got != 0.65 {
		t.Fatalf("completed island should use steady dot (0.65), got %v", got)
	}

	expLayout := computeIslandLayout(done, 96, 1280, 80, 1, 1)
	if expLayout.HasToggle {
		t.Fatal("completed island must not render Pause/Resume toggle button")
	}
	if expLayout.ExpandedStopBtn.width() < expLayout.ExpandedW-scaleDP(96, 32) {
		t.Fatalf("expected full-width Close button in completed expanded layout, got %+v (expandedW=%d)", expLayout.ExpandedStopBtn, expLayout.ExpandedW)
	}
	if got := compactPrimaryText(done); got != "已完成" {
		t.Fatalf("compactPrimaryText(done) = %q, want 已完成", got)
	}
}
