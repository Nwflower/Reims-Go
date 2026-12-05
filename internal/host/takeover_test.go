package host

import (
	"errors"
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
		// Host-injected keyboard events (SendInput / lower-IL injection) pass through
		// consistently with WH_MOUSE_LL's LLMHF_INJECTED filter.
		{"injected letter passes", takeoverWMKeyDown, vkA, takeoverLLKHFInjected, false},
		{"lower-il injected passes", takeoverWMKeyDown, vkReturn, takeoverLLKHFLowerInj, false},
	} {
		if got := shouldSwallowLockedKey(tc.wParam, tc.vk, tc.flags); got != tc.want {
			t.Errorf("%s: shouldSwallowLockedKey(%#x, %#x, %#x) = %v, want %v", tc.name, tc.wParam, tc.vk, tc.flags, got, tc.want)
		}
	}
}

func TestHandleLockedMouseEventPairsDownAndUp(t *testing.T) {
	const wmMouseMove = 0x0200
	m := NewTakeoverMonitor(nil)

	if m.handleLockedMouseEvent(wmMouseMove, 0, true) {
		t.Fatal("WM_MOUSEMOVE must not be swallowed in WH_MOUSE_LL so host cursor stays free")
	}
	// Wheel events over locked VM are swallowed.
	for _, msg := range []uintptr{takeoverWMMouseWheel, takeoverWMMouseHWheel} {
		if !m.handleLockedMouseEvent(msg, 0, true) {
			t.Errorf("wheel message %#x should be swallowed while VM input is locked", msg)
		}
	}
	// Dragging from another Windows app into a locked VM client area and
	// releasing must NOT swallow ButtonUp (prevents sticky drag/pressed state).
	for _, tc := range []struct {
		name      string
		down, up  uintptr
		mouseData uint32
	}{
		{"left", takeoverWMLButtonDown, takeoverWMLButtonUp, 0},
		{"right", takeoverWMRButtonDown, takeoverWMRButtonUp, 0},
		{"middle", takeoverWMMButtonDown, takeoverWMMButtonUp, 0},
		{"x1", takeoverWMXButtonDown, takeoverWMXButtonUp, 1 << 16},
		{"x2", takeoverWMXButtonDown, takeoverWMXButtonUp, 2 << 16},
	} {
		if m.handleLockedMouseEvent(tc.up, tc.mouseData, true) {
			t.Errorf("%s: unpaired ButtonUp over locked VM must pass through to host app", tc.name)
		}
		// Clicking inside locked VM swallows both Down and matching Up.
		if !m.handleLockedMouseEvent(tc.down, tc.mouseData, true) {
			t.Errorf("%s: ButtonDown inside locked VM must be swallowed", tc.name)
		}
		if !m.handleLockedMouseEvent(tc.up, tc.mouseData, true) {
			t.Errorf("%s: paired ButtonUp inside locked VM must be swallowed", tc.name)
		}
		// A second Up without a swallowed Down must pass through.
		if m.handleLockedMouseEvent(tc.up, tc.mouseData, true) {
			t.Errorf("%s: second ButtonUp without swallowed Down must pass through", tc.name)
		}
		// Down inside locked VM followed by Up outside clears state and passes through.
		if !m.handleLockedMouseEvent(tc.down, tc.mouseData, true) {
			t.Errorf("%s: ButtonDown inside locked VM must be swallowed", tc.name)
		}
		if m.handleLockedMouseEvent(tc.up, tc.mouseData, false) {
			t.Errorf("%s: ButtonUp outside locked VM must pass through", tc.name)
		}
		if m.handleLockedMouseEvent(tc.up, tc.mouseData, true) {
			t.Errorf("%s: stale ButtonUp bit must have been cleared after outside release", tc.name)
		}
	}
}

func TestTakeoverMonitorRetriesOnHookFailureAndUnexpectedExit(t *testing.T) {
	m := NewTakeoverMonitor(nil)
	var reported []error
	m.SetOnHookError(func(err error) { reported = append(reported, err) })

	attempts := 0
	var exitFn func()
	stopCalls := 0
	m.startFn = func(onExit func()) (func(), error) {
		attempts++
		if attempts == 1 {
			return nil, errors.New("SetWindowsHookExW failed")
		}
		exitFn = onExit
		return func() { stopCalls++ }, nil
	}

	rules := map[uint32]TakeoverTarget{1234: {VMKey: "macos:dev", LockInput: true}}
	// First attempt fails -> started must reset to false and report error.
	m.SetTargetRules(rules)
	if len(reported) != 1 {
		t.Fatalf("expected 1 reported hook error, got %d", len(reported))
	}
	if m.started {
		t.Fatal("started must be false after hook installation failure")
	}

	// Second call retries and succeeds.
	m.SetTargetRules(rules)
	if attempts != 2 || !m.started {
		t.Fatalf("expected retry attempt=2 and started=true, got attempts=%d started=%v", attempts, m.started)
	}

	// Unexpected message-loop exit resets started so next SetTargetRules restarts hooks.
	exitFn()
	if m.started {
		t.Fatal("started must reset to false after unexpected hook loop exit")
	}
	m.SetTargetRules(rules)
	if attempts != 3 || !m.started {
		t.Fatalf("expected restart attempt=3 after unexpected exit, got attempts=%d started=%v", attempts, m.started)
	}

	m.Close()
	if stopCalls != 1 {
		t.Fatalf("expected active hook stopped on Close, got stopCalls=%d", stopCalls)
	}
}
