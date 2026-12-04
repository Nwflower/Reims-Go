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

func TestShouldSwallowLockedKey(t *testing.T) {
	const (
		wmKeyUp    = 0x0101
		wmSysKeyUp = 0x0105
		vkReturn   = 0x0D
		vkA        = 0x41
		vkF4       = 0x73
		vkPacket   = 0xE7
	)
	// Normal keys & IME VK_PACKET keydowns must be swallowed.
	for _, tc := range []struct {
		name   string
		wParam uintptr
		vk     uint32
		flags  uint32
		want   bool
	}{
		{"letter down", takeoverWMKeyDown, vkA, 0, true},
		{"return down", takeoverWMKeyDown, vkReturn, 0, true},
		{"tab without alt", takeoverWMKeyDown, takeoverVKTab, 0, true},
		{"esc without alt", takeoverWMKeyDown, takeoverVKEscape, 0, true},
		{"alt+f4 blocked", takeoverWMSysKeyDown, vkF4, takeoverLLKHFAlt, true},
		{"vk_packet blocked", takeoverWMKeyDown, vkPacket, 0, true},
		// Host escape combos and all key-ups must pass through.
		{"key up passes", wmKeyUp, vkA, 0, false},
		{"sys key up passes", wmSysKeyUp, takeoverVKTab, takeoverLLKHFAlt, false},
		{"alt key passes", takeoverWMSysKeyDown, takeoverVKLMenu, 0, false},
		{"alt+tab passes", takeoverWMSysKeyDown, takeoverVKTab, takeoverLLKHFAlt, false},
		{"alt+esc passes", takeoverWMSysKeyDown, takeoverVKEscape, takeoverLLKHFAlt, false},
		{"lwin passes", takeoverWMKeyDown, takeoverVKLWin, 0, false},
		{"rwin passes", takeoverWMKeyDown, takeoverVKRWin, 0, false},
	} {
		if got := shouldSwallowLockedKey(tc.wParam, tc.vk, tc.flags); got != tc.want {
			t.Errorf("%s: shouldSwallowLockedKey(%#x, %#x, %#x) = %v, want %v", tc.name, tc.wParam, tc.vk, tc.flags, got, tc.want)
		}
	}
}

func TestShouldSwallowLockedMouse(t *testing.T) {
	const wmMouseMove = 0x0200
	if shouldSwallowLockedMouse(wmMouseMove) {
		t.Fatal("WM_MOUSEMOVE must not be swallowed in WH_MOUSE_LL so host cursor stays free")
	}
	for _, msg := range []uintptr{
		takeoverWMLButtonDown, takeoverWMLButtonUp,
		takeoverWMRButtonDown, takeoverWMRButtonUp,
		takeoverWMMButtonDown, takeoverWMMButtonUp,
		takeoverWMXButtonDown, takeoverWMXButtonUp,
		takeoverWMMouseWheel, takeoverWMMouseHWheel,
	} {
		if !shouldSwallowLockedMouse(msg) {
			t.Errorf("mouse message %#x should be swallowed while VM input is locked", msg)
		}
	}
}
