package vmstart

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/host"
)

const vmDisplayConfigFile = ".reims-go-display.json"

type VMDisplayConfig struct {
	TargetDisplay string `json:"target_display,omitempty"`
}

func NormalizeTargetDisplay(raw string) string {
	target := strings.TrimSpace(raw)
	if strings.EqualFold(target, "auto") || strings.EqualFold(target, "primary") {
		return ""
	}
	return target
}

func ReadVMDisplay(vmDir string) VMDisplayConfig {
	if strings.TrimSpace(vmDir) == "" {
		return VMDisplayConfig{}
	}
	data, err := os.ReadFile(filepath.Join(vmDir, vmDisplayConfigFile))
	var cfg VMDisplayConfig
	if err != nil || json.Unmarshal(data, &cfg) != nil {
		return VMDisplayConfig{}
	}
	cfg.TargetDisplay = NormalizeTargetDisplay(cfg.TargetDisplay)
	return cfg
}

func SaveVMDisplay(vmDir string, cfg VMDisplayConfig) (VMDisplayConfig, error) {
	if strings.TrimSpace(vmDir) == "" {
		return VMDisplayConfig{}, errors.New("VM directory is empty")
	}
	cfg.TargetDisplay = NormalizeTargetDisplay(cfg.TargetDisplay)
	dst := filepath.Join(vmDir, vmDisplayConfigFile)
	if cfg.TargetDisplay == "" {
		if err := os.Remove(dst); err != nil && !errors.Is(err, os.ErrNotExist) {
			return VMDisplayConfig{}, err
		}
		return cfg, nil
	}

	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return VMDisplayConfig{}, err
	}
	tmp, err := os.CreateTemp(vmDir, vmDisplayConfigFile+".*")
	if err != nil {
		return VMDisplayConfig{}, err
	}
	defer os.Remove(tmp.Name())
	_, writeErr := tmp.Write(data)
	if err := errors.Join(writeErr, tmp.Close()); err != nil {
		return VMDisplayConfig{}, err
	}
	if err := os.Rename(tmp.Name(), dst); err != nil {
		return VMDisplayConfig{}, err
	}
	return cfg, nil
}

func ResolveTargetDisplay(cfg VMDisplayConfig, displays []host.DisplayInfo) (target *host.DisplayInfo, fallback bool) {
	if display, ok := host.FindDisplayByName(displays, NormalizeTargetDisplay(cfg.TargetDisplay)); ok {
		return display, false
	}
	return host.PrimaryDisplayOf(displays), true
}

// UsesFixedGuestMode keeps start and resume on the same display geometry.
func UsesFixedGuestMode(vmDir string, displays []host.DisplayInfo, borderless bool, resolution string) bool {
	target, _ := ResolveTargetDisplay(ReadVMDisplay(vmDir), displays)
	return host.ShouldUseFixedGuestMode(borderless, resolution, target)
}
