package overlay

import (
	"fmt"
	"strconv"
	"strings"
)

const (
	modAlt      uint32 = 0x0001
	modControl  uint32 = 0x0002
	modShift    uint32 = 0x0004
	modWin      uint32 = 0x0008
	modNoRepeat uint32 = 0x4000
)

// ParseHotkeyChord parses a human-readable hotkey chord (e.g. "Ctrl+Shift+F12"
// or "Ctrl+Alt+F") into Win32 RegisterHotKey modifier flags (always including
// MOD_NOREPEAT) and a virtual-key code. At least one modifier and one primary
// key are strictly required.
func ParseHotkeyChord(chord string) (mods uint32, vk uint32, err error) {
	parts := strings.Split(strings.TrimSpace(chord), "+")
	if len(parts) < 2 {
		return 0, 0, fmt.Errorf("hotkey chord %q requires at least one modifier and one key", chord)
	}
	var keyPart string
	for _, raw := range parts {
		tok := strings.TrimSpace(raw)
		if tok == "" {
			return 0, 0, fmt.Errorf("empty token in hotkey chord %q", chord)
		}
		switch strings.ToLower(tok) {
		case "ctrl", "control":
			mods |= modControl
		case "shift":
			mods |= modShift
		case "alt", "menu":
			mods |= modAlt
		case "win", "meta", "super":
			mods |= modWin
		default:
			if keyPart != "" {
				return 0, 0, fmt.Errorf("multiple primary keys in hotkey chord %q", chord)
			}
			keyPart = strings.ToUpper(tok)
		}
	}
	if mods == 0 || keyPart == "" {
		return 0, 0, fmt.Errorf("hotkey chord %q must include both modifier(s) and a primary key", chord)
	}
	vk, err = parsePrimaryVK(keyPart)
	if err != nil {
		return 0, 0, err
	}
	return mods | modNoRepeat, vk, nil
}

func parsePrimaryVK(key string) (uint32, error) {
	if len(key) == 1 {
		ch := key[0]
		if (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') {
			return uint32(ch), nil
		}
	}
	if strings.HasPrefix(key, "F") && len(key) >= 2 && len(key) <= 3 {
		n, err := strconv.Atoi(key[1:])
		if err == nil && n >= 1 && n <= 24 {
			return uint32(0x70 + n - 1), nil // VK_F1 .. VK_F24
		}
	}
	switch key {
	case "PAUSE":
		return 0x13, nil
	case "HOME":
		return 0x24, nil
	case "END":
		return 0x23, nil
	case "INSERT":
		return 0x2D, nil
	case "DELETE":
		return 0x2E, nil
	default:
		return 0, fmt.Errorf("unsupported hotkey primary key %q", key)
	}
}
