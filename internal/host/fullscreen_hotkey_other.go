//go:build !windows

package host

type fullscreenHotkeyHook struct{}

func startFullscreenHotkeyHook(_ *FullscreenHotkeyService) *fullscreenHotkeyHook { return nil }

func (h *fullscreenHotkeyHook) Close() {}

func (h *fullscreenHotkeyHook) active() bool { return false }

func IsForegroundDisplayWindow(_ uintptr, _ uint32) bool { return false }
