package qmp

import "strconv"

// QKeyCode maps a Windows virtual-key code from an app window to a macOS guest
// key. Windows Ctrl acts as Command for familiar shortcuts, and the Windows
// key acts as Control. OEM punctuation follows the US keyboard layout.
// An empty result means the virtual key has no mapping.
func QKeyCode(vk uint32) string {
	switch {
	case vk >= 'A' && vk <= 'Z':
		return string(rune(vk - 'A' + 'a'))
	case vk >= '0' && vk <= '9':
		return string(rune(vk))
	case vk >= 0x60 && vk <= 0x69: // VK_NUMPAD0 through VK_NUMPAD9
		return "kp_" + strconv.FormatUint(uint64(vk-0x60), 10)
	case vk >= 0x70 && vk <= 0x87: // VK_F1 through VK_F24
		return "f" + strconv.FormatUint(uint64(vk-0x70+1), 10)
	default:
		return windowsVirtualKeys[vk]
	}
}

var windowsVirtualKeys = map[uint32]string{
	0x08: "backspace",     // VK_BACK
	0x09: "tab",           // VK_TAB
	0x0D: "ret",           // VK_RETURN
	0x10: "shift",         // VK_SHIFT
	0x11: "meta_l",        // VK_CONTROL
	0x12: "alt",           // VK_MENU
	0x13: "pause",         // VK_PAUSE
	0x14: "caps_lock",     // VK_CAPITAL
	0x1B: "esc",           // VK_ESCAPE
	0x20: "spc",           // VK_SPACE
	0x21: "pgup",          // VK_PRIOR
	0x22: "pgdn",          // VK_NEXT
	0x23: "end",           // VK_END
	0x24: "home",          // VK_HOME
	0x25: "left",          // VK_LEFT
	0x26: "up",            // VK_UP
	0x27: "right",         // VK_RIGHT
	0x28: "down",          // VK_DOWN
	0x2C: "print",         // VK_SNAPSHOT
	0x2D: "insert",        // VK_INSERT
	0x2E: "delete",        // VK_DELETE
	0x5B: "ctrl",          // VK_LWIN
	0x5C: "ctrl_r",        // VK_RWIN
	0x5D: "menu",          // VK_APPS
	0x6A: "kp_multiply",   // VK_MULTIPLY
	0x6B: "kp_add",        // VK_ADD
	0x6D: "kp_subtract",   // VK_SUBTRACT
	0x6E: "kp_decimal",    // VK_DECIMAL
	0x6F: "kp_divide",     // VK_DIVIDE
	0x90: "num_lock",      // VK_NUMLOCK
	0x91: "scroll_lock",   // VK_SCROLL
	0xA0: "shift",         // VK_LSHIFT
	0xA1: "shift_r",       // VK_RSHIFT
	0xA2: "meta_l",        // VK_LCONTROL
	0xA3: "meta_r",        // VK_RCONTROL
	0xA4: "alt",           // VK_LMENU
	0xA5: "alt_r",         // VK_RMENU
	0xBA: "semicolon",     // VK_OEM_1
	0xBB: "equal",         // VK_OEM_PLUS
	0xBC: "comma",         // VK_OEM_COMMA
	0xBD: "minus",         // VK_OEM_MINUS
	0xBE: "dot",           // VK_OEM_PERIOD
	0xBF: "slash",         // VK_OEM_2
	0xC0: "grave_accent",  // VK_OEM_3
	0xDB: "bracket_left",  // VK_OEM_4
	0xDC: "backslash",     // VK_OEM_5
	0xDD: "bracket_right", // VK_OEM_6
	0xDE: "apostrophe",    // VK_OEM_7
	0xE2: "less",          // VK_OEM_102
}
