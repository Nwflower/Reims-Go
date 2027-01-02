// Package overlay implements the zero-WebView2 native-mode full-screen
// backdrop + centered DirectWrite progress/exit card, keyboard focus model,
// and 250ms multi-channel hotkey deduplicator per docs/specs/native-mode-windows-v1.md §4.1.
package overlay

import (
	"strings"
	"sync"
	"time"
)

const defaultHotkeyDedupWindow = 250 * time.Millisecond

// HotkeyChannel identifies which capture path observed the exit hotkey.
type HotkeyChannel string

const (
	ChannelKeyboardHook   HotkeyChannel = "wh_keyboard_ll"
	ChannelRegisterHotKey HotkeyChannel = "register_hotkey"
	ChannelEngineIPC      HotkeyChannel = "engine_ipc"
)

// HotkeyDeduplicator collapses simultaneous exit-hotkey deliveries across
// WH_KEYBOARD_LL, RegisterHotKey, and engine input.hotkey within a 250ms
// monotonic window while rejecting stale session generations.
type HotkeyDeduplicator struct {
	mu       sync.Mutex
	window   time.Duration
	now      func() time.Time
	lastGen  uint64
	lastKey  string
	lastFire time.Time
}

// NewHotkeyDeduplicator constructs a multi-channel hotkey deduplicator.
func NewHotkeyDeduplicator(window time.Duration) *HotkeyDeduplicator {
	if window <= 0 {
		window = defaultHotkeyDedupWindow
	}
	return &HotkeyDeduplicator{
		window: window,
		now:    time.Now,
	}
}

// Accept reports whether an exit-hotkey trigger for (sessionGen, hotkey) should
// open/toggle the exit prompt. Rejects zero or mismatched sessionGen and
// suppresses duplicate triggers within the monotonic dedup window.
func (d *HotkeyDeduplicator) Accept(activeSessionGen, triggerSessionGen uint64, hotkey string, _ HotkeyChannel) bool {
	if activeSessionGen == 0 || triggerSessionGen != activeSessionGen {
		return false
	}
	normKey := strings.ToLower(strings.TrimSpace(hotkey))
	if normKey == "" {
		normKey = "default"
	}
	now := d.now()
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.lastGen == activeSessionGen && d.lastKey == normKey && !d.lastFire.IsZero() && now.Sub(d.lastFire) < d.window {
		return false
	}
	d.lastGen = activeSessionGen
	d.lastKey = normKey
	d.lastFire = now
	return true
}
