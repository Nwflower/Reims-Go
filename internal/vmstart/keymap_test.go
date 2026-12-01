package vmstart

import (
	"maps"
	"os"
	"path/filepath"
	"testing"
)

func TestVMKeymapPersistence(t *testing.T) {
	dir := t.TempDir()
	if got := ReadVMKeymap(dir); got.Preset != KeymapOff {
		t.Fatalf("default = %+v", got)
	}
	cfg := VMKeymapConfig{Preset: " CUSTOM ", Bindings: map[HostModifier]GuestModifier{
		" LWIN ": " LCMD ", "capslock": "esc", "lctrl": "lctrl", "rwin": "default",
	}}
	want := map[HostModifier]GuestModifier{"lwin": "lcmd", "capslock": "esc"}
	for i := 0; i < 2; i++ {
		got, err := SaveVMKeymap(dir, cfg)
		if err != nil || got.Preset != KeymapCustom || !maps.Equal(got.Bindings, want) {
			t.Fatalf("save = %+v, %v", got, err)
		}
	}
	for _, bad := range []VMKeymapConfig{
		{Preset: "bad"},
		{Preset: KeymapCustom, Bindings: map[HostModifier]GuestModifier{"win": "esc"}},
		{Preset: KeymapCustom, Bindings: map[HostModifier]GuestModifier{"lwin": "bad"}},
		{Preset: KeymapCustom, Bindings: map[HostModifier]GuestModifier{"lwin": "lcmd", " LWIN": "esc"}},
	} {
		if _, err := SaveVMKeymap(dir, bad); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	if got := ReadVMKeymap(dir); got.Preset != KeymapCustom || !maps.Equal(got.Bindings, want) {
		t.Fatalf("read after invalid updates = %+v", got)
	}
	if _, err := SaveVMKeymap(dir, DefaultVMKeymapConfig()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, keymapConfigFile)); !os.IsNotExist(err) {
		t.Fatalf("disabled config was not removed: %v", err)
	}
}

func TestKeymapPresets(t *testing.T) {
	for _, tc := range []struct {
		preset KeymapPreset
		want   map[HostModifier]GuestModifier
	}{
		{KeymapOff, nil},
		{KeymapWinToCmd, map[HostModifier]GuestModifier{"lwin": "lcmd", "rwin": "rcmd"}},
		{KeymapSwapAltWin, map[HostModifier]GuestModifier{"lwin": "lopt", "rwin": "ropt", "lalt": "lcmd", "ralt": "rcmd"}},
	} {
		bindings := ResolveKeymapBindings(VMKeymapConfig{Preset: tc.preset})
		if !maps.Equal(bindings, tc.want) || NeedsGuestCarrier(bindings) != (len(tc.want) > 0) {
			t.Fatalf("%s = %v", tc.preset, bindings)
		}
	}
}
