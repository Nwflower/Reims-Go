package host

import (
	"testing"
	"time"
)

func TestTakeoverMonitorMouseMoveThreshold(t *testing.T) {
	m := NewTakeoverMonitor(nil)
	t0 := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

	// First move establishes anchor; small jitter must not trigger takeover.
	if m.evalMouseMove("macos:dev", 100, 100, t0) {
		t.Fatal("first sample should only set anchor")
	}
	if m.evalMouseMove("macos:dev", 108, 106, t0.Add(50*time.Millisecond)) {
		t.Fatal("14px jitter must not trigger takeover")
	}
	// Cumulative displacement reaching 24px triggers takeover.
	if !m.evalMouseMove("macos:dev", 116, 110, t0.Add(100*time.Millisecond)) {
		t.Fatal("26px displacement should trigger takeover")
	}
	// Anchor resets after triggering, so another 5px does not immediately refire.
	if m.evalMouseMove("macos:dev", 119, 112, t0.Add(120*time.Millisecond)) {
		t.Fatal("5px after reset should not refire")
	}
	// Leaving the client area clears the anchor.
	if m.evalMouseMove("", 0, 0, t0.Add(150*time.Millisecond)) {
		t.Fatal("leaving client area should not trigger takeover")
	}
	if m.evalMouseMove("macos:dev", 200, 200, t0.Add(180*time.Millisecond)) {
		t.Fatal("re-entering client area should establish fresh anchor")
	}
}
