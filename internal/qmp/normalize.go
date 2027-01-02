package qmp

import (
	"errors"
	"fmt"
	"strings"
)

func NormalizeKeyCode(key string) (string, error) {
	if key == " " {
		return "spc", nil
	}
	code := strings.ToLower(strings.TrimSpace(key))
	switch code {
	case "space":
		code = "spc"
	case "escape":
		code = "esc"
	case "enter", "return":
		code = "ret"
	case "pageup":
		code = "page_up"
	case "pagedown":
		code = "page_down"
	}
	if code == "" {
		return "", errors.New("key is required")
	}
	for _, r := range code {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' {
			return "", fmt.Errorf("unsupported key code %q", key)
		}
	}
	return code, nil
}

// NormalizeHeldKey maps a key or modifier name to the QMP key code that
// SendKey and ReleaseInputs take, so a caller can hold Command as well as A.
func NormalizeHeldKey(key string) (string, error) {
	if code, err := NormalizeModifier(key); err == nil {
		return code, nil
	}
	return NormalizeKeyCode(key)
}

func NormalizeModifier(modifier string) (string, error) {
	code := strings.ToLower(strings.TrimSpace(modifier))
	switch code {
	case "cmd", "command", "meta", "super":
		code = "meta_l"
	case "shift_l":
		code = "shift"
	case "ctrl", "ctrl_l", "control":
		code = "ctrl"
	case "alt_l", "option", "option_l":
		code = "alt"
	case "option_r":
		code = "alt_r"
	}
	switch code {
	case "shift", "shift_r", "ctrl", "ctrl_r", "alt", "alt_r", "meta_l", "meta_r":
		return code, nil
	default:
		return "", fmt.Errorf("unsupported key modifier %q", modifier)
	}
}
