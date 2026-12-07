package host

import (
	"math"
	"sync"
	"sync/atomic"
)

const (
	aspectMinClientW = 480
	aspectMinClientH = 300
)

type AspectLockTarget struct {
	PID            uint32
	RatioW, RatioH int
}

// AspectLockService owns the move/resize hook for VMs without native aspect lock.
type AspectLockService struct {
	mu      sync.Mutex
	applyMu sync.RWMutex
	targets atomic.Pointer[map[uint32]*AspectLockTarget]
	hook    *aspectLockHook
	closed  bool
}

func (s *AspectLockService) Sync(targets []AspectLockTarget) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	if len(targets) == 0 {
		s.stopLocked()
		return
	}
	byPID := make(map[uint32]*AspectLockTarget, len(targets))
	for _, target := range targets {
		// Keep the identity of unchanged targets across polls during a drag.
		if previous := s.target(target.PID); previous != nil && *previous == target {
			byPID[target.PID] = previous
		} else {
			byPID[target.PID] = &target
		}
	}
	s.applyMu.Lock()
	s.targets.Store(&byPID)
	s.applyMu.Unlock()
	if s.hook == nil || !s.hook.active() {
		s.hook = startAspectLockHook(s)
	}
}

func (s *AspectLockService) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	s.stopLocked()
}

func (s *AspectLockService) target(pid uint32) *AspectLockTarget {
	if targets := s.targets.Load(); targets != nil {
		return (*targets)[pid]
	}
	return nil
}

func (s *AspectLockService) stopLocked() {
	s.applyMu.Lock()
	s.targets.Store(nil)
	s.applyMu.Unlock()
	// The hook thread may still need applyMu to reject its last callback.
	if s.hook != nil {
		s.hook.Close()
		s.hook = nil
	}
}

// ComputeAspectSnappedRect returns the adjusted outer bounds after a user resize.
func ComputeAspectSnappedRect(beforeClient, afterClient, beforeWindow, afterWindow, workArea WindowRect, ratioW, ratioH, minClientW, minClientH int) (WindowRect, bool) {
	if ratioW <= 0 || ratioH <= 0 {
		return WindowRect{}, false
	}
	bw, bh := float64(beforeClient.Right-beforeClient.Left), float64(beforeClient.Bottom-beforeClient.Top)
	w, h := float64(afterClient.Right-afterClient.Left), float64(afterClient.Bottom-afterClient.Top)
	if w == bw && h == bh {
		return WindowRect{}, false
	}
	rw, rh := float64(ratioW), float64(ratioH)
	if math.Abs(w*rh-h*rw) <= 2*max(rw, rh) {
		return WindowRect{}, false
	}

	// Compare fractional size changes to choose the dominant axis on a corner drag.
	scale := w / rw
	if w == bw || (h != bh && math.Abs(h-bh)*bw > math.Abs(w-bw)*bh) {
		scale = h / rh
	}
	frameW := float64(afterWindow.Right-afterWindow.Left) - w
	frameH := float64(afterWindow.Bottom-afterWindow.Top) - h
	if minClientW <= 0 {
		minClientW = aspectMinClientW
	}
	if minClientH <= 0 {
		minClientH = aspectMinClientH
	}
	minScale := max(float64(minClientW)/rw, float64(minClientH)/rh)
	maxScale := min((float64(workArea.Right-workArea.Left)-frameW)/rw, (float64(workArea.Bottom-workArea.Top)-frameH)/rh)
	if maxScale < minScale {
		return WindowRect{}, false
	}
	scale = min(max(scale, minScale), maxScale)
	width, height := int32(math.Round(scale*rw)+frameW), int32(math.Round(scale*rh)+frameH)
	left, top := afterWindow.Left, afterWindow.Top
	if afterWindow.Left != beforeWindow.Left && afterWindow.Right == beforeWindow.Right {
		left = afterWindow.Right - width
	}
	if afterWindow.Top != beforeWindow.Top && afterWindow.Bottom == beforeWindow.Bottom {
		top = afterWindow.Bottom - height
	}
	left = min(max(left, workArea.Left), workArea.Right-width)
	top = min(max(top, workArea.Top), workArea.Bottom-height)
	return WindowRect{Left: left, Top: top, Right: left + width, Bottom: top + height}, true
}
