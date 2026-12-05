package host

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
)

const DefaultFullscreenHotkey = "Ctrl+Shift+F"

type FullscreenHotkey struct {
	Ctrl, Shift, Alt, Win bool
	VK                    uint32
	Key                   string
}

var fullscreenNamedKeys = map[string]struct {
	vk  uint32
	key string
}{
	"ENTER": {0x0D, "Enter"}, "RETURN": {0x0D, "Enter"},
	"SPACE": {0x20, "Space"}, "TAB": {0x09, "Tab"},
	"ESCAPE": {0x1B, "Escape"}, "ESC": {0x1B, "Escape"},
	"BACKSPACE": {0x08, "Backspace"},
	"INSERT":    {0x2D, "Insert"}, "DELETE": {0x2E, "Delete"},
	"HOME": {0x24, "Home"}, "END": {0x23, "End"},
	"PAGEUP": {0x21, "PageUp"}, "PAGEDOWN": {0x22, "PageDown"},
	"UP": {0x26, "Up"}, "DOWN": {0x28, "Down"},
	"LEFT": {0x25, "Left"}, "RIGHT": {0x27, "Right"},
}

func ParseFullscreenHotkey(raw string) (FullscreenHotkey, string, error) {
	if strings.TrimSpace(raw) == "" {
		raw = DefaultFullscreenHotkey
	}
	var hk FullscreenHotkey
	for _, part := range strings.Split(raw, "+") {
		token := strings.ToUpper(strings.TrimSpace(part))
		var mod *bool
		switch token {
		case "CTRL", "CONTROL":
			mod = &hk.Ctrl
		case "SHIFT":
			mod = &hk.Shift
		case "ALT", "OPTION":
			mod = &hk.Alt
		case "WIN", "META", "SUPER":
			mod = &hk.Win
		}
		if mod != nil {
			if *mod {
				return FullscreenHotkey{}, "", fmt.Errorf("duplicate hotkey modifier %q", part)
			}
			*mod = true
			continue
		}
		if hk.VK != 0 {
			return FullscreenHotkey{}, "", fmt.Errorf("expected one hotkey key, found additional key %q", part)
		}
		switch {
		case len(token) == 1 && (token[0] >= 'A' && token[0] <= 'Z' || token[0] >= '0' && token[0] <= '9'):
			hk.VK, hk.Key = uint32(token[0]), token
		case len(token) == 2 && token[0] == 'F' && token[1] >= '1' && token[1] <= '9':
			hk.VK, hk.Key = 0x70+uint32(token[1]-'1'), token
		case token == "F10" || token == "F11" || token == "F12":
			hk.VK, hk.Key = 0x79+uint32(token[2]-'0'), token
		default:
			key, ok := fullscreenNamedKeys[token]
			if !ok {
				return FullscreenHotkey{}, "", fmt.Errorf("unsupported hotkey key %q", part)
			}
			hk.VK, hk.Key = key.vk, key.key
		}
	}
	if hk.VK == 0 {
		return FullscreenHotkey{}, "", fmt.Errorf("hotkey requires a key")
	}
	var parts []string
	if hk.Ctrl {
		parts = append(parts, "Ctrl")
	}
	if hk.Shift {
		parts = append(parts, "Shift")
	}
	if hk.Alt {
		parts = append(parts, "Alt")
	}
	if hk.Win {
		parts = append(parts, "Win")
	}
	if len(parts) == 0 && (hk.VK < 0x70 || hk.VK > 0x7B) {
		return FullscreenHotkey{}, "", fmt.Errorf("hotkey %q requires a modifier", hk.Key)
	}
	canonical := strings.Join(append(parts, hk.Key), "+")
	if hk.Ctrl && hk.Alt && hk.Key == "Delete" || hk.Alt && (hk.Key == "F4" || hk.Key == "Tab") || hk.Win && hk.Key == "L" {
		return FullscreenHotkey{}, "", fmt.Errorf("hotkey %q is reserved by Windows", canonical)
	}
	return hk, canonical, nil
}

type FullscreenHotkeyMods struct{ Ctrl, Shift, Alt, Win bool }

type FullscreenHotkeyMatcher struct {
	Hotkey       FullscreenHotkey
	down         bool
	suppressedVK uint32
}

func (m *FullscreenHotkeyMatcher) Handle(vk uint32, isDown bool, isForegroundVM bool, mods FullscreenHotkeyMods) (consume bool, trigger bool) {
	if vk != 0 && vk == m.suppressedVK {
		if !isDown {
			m.suppressedVK = 0
		}
		return true, false
	}
	if vk != m.Hotkey.VK {
		return false, false
	}
	if !isDown {
		m.down = false
		return false, false
	}
	if m.down {
		return false, false
	}
	if m.suppressedVK == 0 && isForegroundVM && mods == (FullscreenHotkeyMods{
		Ctrl: m.Hotkey.Ctrl, Shift: m.Hotkey.Shift, Alt: m.Hotkey.Alt, Win: m.Hotkey.Win,
	}) {
		m.suppressedVK = vk
		return true, true
	}
	m.down = true
	return false, false
}

func (m *FullscreenHotkeyMatcher) Reset() {
	m.down = false
	m.suppressedVK = 0
}

func (m *FullscreenHotkeyMatcher) setHotkey(hotkey FullscreenHotkey) {
	if hotkey != m.Hotkey {
		m.down = false
		m.Hotkey = hotkey
	}
}

const (
	vkLWin   = 0x5B
	vkRWin   = 0x5C
	vkLShift = 0xA0
	vkRShift = 0xA1
	vkLCtrl  = 0xA2
	vkRCtrl  = 0xA3
	vkLAlt   = 0xA4
	vkRAlt   = 0xA5
)

var fullscreenModifierVKs = [...]uint32{vkLCtrl, vkRCtrl, vkLShift, vkRShift, vkLAlt, vkRAlt, vkLWin, vkRWin}

type fullscreenPhysicalModifiers struct {
	down          [len(fullscreenModifierVKs)]bool
	asyncReliable [len(fullscreenModifierVKs)]bool
}

func (m *fullscreenPhysicalModifiers) handle(vk uint32, down, injected bool) {
	for i, modifier := range fullscreenModifierVKs {
		if vk != modifier {
			continue
		}
		m.asyncReliable[i] = !injected
		if !injected {
			m.down[i] = down
		}
		return
	}
}

func (m *fullscreenPhysicalModifiers) mods() FullscreenHotkeyMods {
	return FullscreenHotkeyMods{
		Ctrl: m.down[0] || m.down[1], Shift: m.down[2] || m.down[3],
		Alt: m.down[4] || m.down[5], Win: m.down[6] || m.down[7],
	}
}

type fullscreenHotkeySettings struct {
	hotkey    FullscreenHotkey
	targets   map[uint32]IMETarget
	onTrigger func(IMETarget, uintptr)
}

// FullscreenHotkeyService owns the shortcut hook independently of input plugins.
type FullscreenHotkeyService struct {
	mu       sync.Mutex
	settings atomic.Pointer[fullscreenHotkeySettings]
	hook     *fullscreenHotkeyHook
	closed   bool
}

func (s *FullscreenHotkeyService) Sync(enabled bool, hotkey FullscreenHotkey, targets []IMETarget, onTrigger func(IMETarget, uintptr)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	if !enabled || len(targets) == 0 {
		s.stopLocked()
		return
	}
	byPID := make(map[uint32]IMETarget, len(targets))
	for _, target := range targets {
		byPID[target.PID] = target
	}
	s.settings.Store(&fullscreenHotkeySettings{hotkey: hotkey, targets: byPID, onTrigger: onTrigger})
	if s.hook == nil || !s.hook.active() {
		s.hook = startFullscreenHotkeyHook(s)
	}
}

func (s *FullscreenHotkeyService) HookActive() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hook != nil && s.hook.active()
}

func (s *FullscreenHotkeyService) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	s.stopLocked()
}

func (s *FullscreenHotkeyService) stopLocked() {
	s.settings.Store(nil)
	if s.hook != nil {
		s.hook.Close()
		s.hook = nil
	}
}
