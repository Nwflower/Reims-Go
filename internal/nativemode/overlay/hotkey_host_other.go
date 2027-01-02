//go:build !windows

package overlay

import "errors"

// HostExitHotkey represents a host-registered fallback exit hotkey channel.
type HostExitHotkey struct{}

// StartHostExitHotkey validates chord and returns ErrUnsupported off Windows
// (Linux native mode receives hotkeys via the Wayland kiosk compositor or
// engine input.hotkey channel).
func StartHostExitHotkey(chord string, _ func(HotkeyChannel)) (*HostExitHotkey, error) {
	if _, _, err := ParseHotkeyChord(chord); err != nil {
		return nil, err
	}
	return nil, errors.New("Win32 RegisterHotKey host channel is Windows-only")
}

// Close is a no-op off Windows.
func (*HostExitHotkey) Close() {}
