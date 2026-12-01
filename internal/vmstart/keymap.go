package vmstart

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type KeymapPreset string
type HostModifier string
type GuestModifier string

const (
	KeymapOff        KeymapPreset = "off"
	KeymapWinToCmd   KeymapPreset = "win_to_cmd"
	KeymapSwapAltWin KeymapPreset = "swap_alt_win"
	KeymapCustom     KeymapPreset = "custom"
	keymapConfigFile              = ".reims-go-keymap.json"
)

type VMKeymapConfig struct {
	Preset   KeymapPreset                   `json:"preset"`
	Bindings map[HostModifier]GuestModifier `json:"bindings,omitempty"`
}

func DefaultVMKeymapConfig() VMKeymapConfig { return VMKeymapConfig{Preset: KeymapOff} }

func NormalizeKeymapPreset(p KeymapPreset) KeymapPreset {
	switch p = KeymapPreset(normalizeKeymapValue(string(p))); p {
	case KeymapWinToCmd, KeymapSwapAltWin, KeymapCustom:
		return p
	default:
		return KeymapOff
	}
}

func normalizeKeymapValue(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

func PresetBindings(p KeymapPreset) map[HostModifier]GuestModifier {
	switch NormalizeKeymapPreset(p) {
	case KeymapWinToCmd:
		return map[HostModifier]GuestModifier{"lwin": "lcmd", "rwin": "rcmd"}
	case KeymapSwapAltWin:
		return map[HostModifier]GuestModifier{"lalt": "lcmd", "ralt": "rcmd", "lwin": "lopt", "rwin": "ropt"}
	default:
		return map[HostModifier]GuestModifier{}
	}
}

func validHostModifier(k HostModifier) bool {
	switch k {
	case "lwin", "rwin", "lalt", "ralt", "lctrl", "rctrl", "capslock":
		return true
	}
	return false
}

func validGuestModifier(k GuestModifier) bool {
	switch k {
	case "", "default", "lcmd", "rcmd", "lopt", "ropt", "lctrl", "rctrl", "esc", "disabled":
		return true
	}
	return false
}

func ResolveKeymapBindings(cfg VMKeymapConfig) map[HostModifier]GuestModifier {
	bindings := PresetBindings(cfg.Preset)
	if NormalizeKeymapPreset(cfg.Preset) != KeymapCustom {
		return bindings
	}
	for rawHost, rawGuest := range cfg.Bindings {
		k := HostModifier(normalizeKeymapValue(string(rawHost)))
		v := GuestModifier(normalizeKeymapValue(string(rawGuest)))
		if validHostModifier(k) && validGuestModifier(v) && v != "" && v != "default" && string(k) != string(v) {
			bindings[k] = v
		}
	}
	return bindings
}

func NeedsGuestCarrier(bindings map[HostModifier]GuestModifier) bool {
	for _, v := range bindings {
		switch v {
		case "lcmd", "rcmd", "lopt", "ropt":
			return true
		}
	}
	return false
}

func ReadVMKeymap(vmDir string) VMKeymapConfig {
	if strings.TrimSpace(vmDir) == "" {
		return DefaultVMKeymapConfig()
	}
	data, err := os.ReadFile(filepath.Join(vmDir, keymapConfigFile))
	var cfg VMKeymapConfig
	if err != nil || json.Unmarshal(data, &cfg) != nil {
		return DefaultVMKeymapConfig()
	}
	cfg.Preset = NormalizeKeymapPreset(cfg.Preset)
	if cfg.Preset == KeymapCustom {
		cfg.Bindings = ResolveKeymapBindings(cfg)
	} else {
		cfg.Bindings = nil
	}
	return cfg
}

func SaveVMKeymap(vmDir string, cfg VMKeymapConfig) (VMKeymapConfig, error) {
	if strings.TrimSpace(vmDir) == "" {
		return VMKeymapConfig{}, errors.New("VM directory is empty")
	}
	cfg.Preset = KeymapPreset(normalizeKeymapValue(string(cfg.Preset)))
	if cfg.Preset != KeymapOff && NormalizeKeymapPreset(cfg.Preset) == KeymapOff {
		return VMKeymapConfig{}, fmt.Errorf("invalid keymap preset %q", cfg.Preset)
	}
	seen := make(map[HostModifier]bool, len(cfg.Bindings))
	for rawHost, rawGuest := range cfg.Bindings {
		k := HostModifier(normalizeKeymapValue(string(rawHost)))
		v := GuestModifier(normalizeKeymapValue(string(rawGuest)))
		if !validHostModifier(k) || !validGuestModifier(v) || seen[k] {
			return VMKeymapConfig{}, fmt.Errorf("invalid keymap binding %q → %q", rawHost, rawGuest)
		}
		seen[k] = true
	}
	dst := filepath.Join(vmDir, keymapConfigFile)
	if cfg.Preset == KeymapOff {
		err := os.Remove(dst)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return VMKeymapConfig{}, err
		}
		return DefaultVMKeymapConfig(), nil
	}
	if cfg.Preset == KeymapCustom {
		cfg.Bindings = ResolveKeymapBindings(cfg)
	} else {
		cfg.Bindings = nil
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return VMKeymapConfig{}, err
	}
	tmp, err := os.CreateTemp(vmDir, keymapConfigFile+".*")
	if err != nil {
		return VMKeymapConfig{}, err
	}
	defer os.Remove(tmp.Name())
	_, writeErr := tmp.Write(data)
	if err := errors.Join(writeErr, tmp.Close()); err != nil {
		return VMKeymapConfig{}, err
	}
	if err := os.Rename(tmp.Name(), dst); err != nil {
		return VMKeymapConfig{}, err
	}
	return cfg, nil
}
