package fyrun

import (
	"fmt"
	"strconv"
	"strings"
)

// EvdevCode maps QKeyCode names, DOM KeyboardEvent.code values, and US
// punctuation to Linux evdev keycodes (1..=248) for FyRun ARM64 VirtIO Input.
func (ConsoleClient) EvdevCode(key string) (uint16, error) {
	if key == " " {
		return 57, nil
	}
	name := strings.ToLower(strings.TrimSpace(key))
	if code, ok := evdevKeys[name]; ok {
		return code, nil
	}
	if letter := strings.TrimPrefix(name, "key"); len(letter) == 1 && letter[0] >= 'a' && letter[0] <= 'z' {
		return evdevLetters[letter[0]-'a'], nil
	}
	for _, p := range []string{"digit", ""} {
		if digit, ok := strings.CutPrefix(name, p); ok && len(digit) == 1 && digit[0] >= '0' && digit[0] <= '9' {
			if digit[0] == '0' {
				return 11, nil
			}
			return 2 + uint16(digit[0]-'1'), nil
		}
	}
	for _, p := range []string{"numpad", "kp_"} {
		if digit, ok := strings.CutPrefix(name, p); ok && len(digit) == 1 && digit[0] >= '0' && digit[0] <= '9' {
			return evdevKeypadDigits[digit[0]-'0'], nil
		}
	}
	if num, ok := strings.CutPrefix(name, "f"); ok {
		if n, err := strconv.Atoi(num); err == nil && n >= 1 && n <= 24 && strconv.Itoa(n) == num {
			switch {
			case n <= 10:
				return 59 + uint16(n-1), nil
			case n == 11:
				return 87, nil
			case n == 12:
				return 88, nil
			default:
				return 183 + uint16(n-13), nil
			}
		}
	}
	return 0, fmt.Errorf("unsupported evdev key %q", key)
}

// ASCIIEvdevKey maps a printable ASCII character (including newline/tab) to an
// evdev keycode and whether Left Shift must be held.
func ASCIIEvdevKey(r rune) (uint16, bool, bool) {
	switch {
	case r >= 'a' && r <= 'z':
		return evdevLetters[r-'a'], false, true
	case r >= 'A' && r <= 'Z':
		return evdevLetters[r-'A'], true, true
	case r >= '1' && r <= '9':
		return 2 + uint16(r-'1'), false, true
	case r == '0':
		return 11, false, true
	case r == ' ':
		return 57, false, true
	case r == '\n' || r == '\r':
		return 28, false, true
	case r == '\t':
		return 15, false, true
	}
	if entry, ok := evdevASCIIPunct[r]; ok {
		return entry.code, entry.shift, true
	}
	return 0, false, false
}

var evdevLetters = [26]uint16{
	30, 48, 46, 32, 18, 33, 34, 35, 23, 36, 37, 38, 50,
	49, 24, 25, 16, 19, 31, 20, 22, 47, 17, 45, 21, 44,
}

var evdevKeypadDigits = [10]uint16{82, 79, 80, 81, 75, 76, 77, 71, 72, 73}

var evdevKeys = map[string]uint16{
	"ret": 28, "enter": 28, "return": 28, "esc": 1, "escape": 1,
	"backspace": 14, "tab": 15, "spc": 57, "space": 57,
	"minus": 12, "-": 12, "equal": 13, "=": 13,
	"bracket_left": 26, "bracketleft": 26, "[": 26,
	"bracket_right": 27, "bracketright": 27, "]": 27,
	"backslash": 43, "\\": 43, "semicolon": 39, ";": 39,
	"apostrophe": 40, "quote": 40, "'": 40, "grave_accent": 41, "backquote": 41, "`": 41,
	"comma": 51, ",": 51, "dot": 52, "period": 52, ".": 52, "slash": 53, "/": 53,
	"caps_lock": 58, "capslock": 58, "print": 99, "sysrq": 99, "printscreen": 99,
	"scroll_lock": 70, "scrolllock": 70, "pause": 119, "insert": 110, "home": 102,
	"pgup": 104, "page_up": 104, "pageup": 104, "delete": 111, "del": 111, "end": 107,
	"pgdn": 109, "page_down": 109, "pagedown": 109,
	"right": 106, "arrowright": 106, "left": 105, "arrowleft": 105,
	"down": 108, "arrowdown": 108, "up": 103, "arrowup": 103,
	"num_lock": 69, "numlock": 69, "kp_divide": 98, "numpaddivide": 98,
	"kp_multiply": 55, "numpadmultiply": 55, "kp_subtract": 74, "numpadsubtract": 74,
	"kp_add": 78, "numpadadd": 78, "kp_enter": 96, "numpadenter": 96,
	"kp_decimal": 83, "numpaddecimal": 83, "less": 86, "intlbackslash": 86,
	"menu": 127, "contextmenu": 127, "power": 116, "kp_equals": 117, "numpadequal": 117,
	"ctrl": 29, "ctrl_l": 29, "control": 29, "controlleft": 29,
	"shift": 42, "shift_l": 42, "shiftleft": 42,
	"alt": 56, "alt_l": 56, "altleft": 56, "option": 56, "option_l": 56, "optionleft": 56,
	"meta": 125, "meta_l": 125, "metaleft": 125, "cmd": 125, "cmd_l": 125, "cmdleft": 125,
	"command": 125, "commandleft": 125, "super": 125, "osleft": 125,
	"ctrl_r": 97, "controlright": 97, "shift_r": 54, "shiftright": 54,
	"alt_r": 100, "altright": 100, "option_r": 100, "optionright": 100,
	"meta_r": 126, "metaright": 126, "cmd_r": 126, "cmdright": 126, "commandright": 126, "osright": 126,
}

var evdevASCIIPunct = map[rune]struct {
	code  uint16
	shift bool
}{
	'!': {2, true}, '@': {3, true}, '#': {4, true}, '$': {5, true}, '%': {6, true},
	'^': {7, true}, '&': {8, true}, '*': {9, true}, '(': {10, true}, ')': {11, true},
	'-': {12, false}, '_': {12, true}, '=': {13, false}, '+': {13, true},
	'[': {26, false}, '{': {26, true}, ']': {27, false}, '}': {27, true},
	'\\': {43, false}, '|': {43, true}, ';': {39, false}, ':': {39, true},
	'\'': {40, false}, '"': {40, true}, '`': {41, false}, '~': {41, true},
	',': {51, false}, '<': {51, true}, '.': {52, false}, '>': {52, true},
	'/': {53, false}, '?': {53, true},
}
