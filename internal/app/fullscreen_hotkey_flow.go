package app

import (
	"strings"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/nativemode/displayctl"
)

type FullscreenHotkeyConfig struct {
	Enabled bool   `json:"enabled"`
	Hotkey  string `json:"hotkey"`
}

type FullscreenHotkeyStatus struct {
	Enabled       bool   `json:"enabled"`
	Hotkey        string `json:"hotkey"`
	DefaultHotkey string `json:"default_hotkey"`
	HookActive    bool   `json:"hook_active"`
}

type fullscreenHotkeyVM struct {
	driverID string
	target   host.IMETarget
}

type fullscreenHotkeyTargetCache struct {
	root      string
	supported map[fullscreenHotkeyVM]bool
}

func (a *App) GetFullscreenHotkey() FullscreenHotkeyStatus {
	a.mu.Lock()
	defer a.mu.Unlock()
	return FullscreenHotkeyStatus{
		Enabled:       a.cfg.FullscreenHotkeyEnabled,
		Hotkey:        displayctl.EffectiveHotkey(a.cfg.FullscreenHotkey),
		DefaultHotkey: host.DefaultFullscreenHotkey,
		HookActive:    a.display.fullscreenHotkey.HookActive(),
	}
}

func (a *App) SetFullscreenHotkey(req FullscreenHotkeyConfig) (FullscreenHotkeyStatus, error) {
	if err := a.requireWritableDataRoot(); err != nil {
		return FullscreenHotkeyStatus{}, err
	}
	_, canonical, err := host.ParseFullscreenHotkey(req.Hotkey)
	if err != nil {
		return FullscreenHotkeyStatus{}, err
	}
	if err := a.setPreference(func(cfg *config.Config) {
		if req.Enabled != cfg.FullscreenHotkeyEnabled && strings.TrimSpace(req.Hotkey) == "" {
			canonical = displayctl.EffectiveHotkey(cfg.FullscreenHotkey)
		}
		cfg.FullscreenHotkeyEnabled = req.Enabled
		cfg.FullscreenHotkey = canonical
	}); err != nil {
		return FullscreenHotkeyStatus{}, err
	}

	a.syncFullscreenHotkeyTargets()
	a.emitStateChanged()
	return a.GetFullscreenHotkey(), nil
}

func (a *App) syncFullscreenHotkeyTargets() {
	a.display.fullscreenSyncMu.Lock()
	defer a.display.fullscreenSyncMu.Unlock()
	a.mu.Lock()
	enabled, raw, root := a.cfg.FullscreenHotkeyEnabled, a.cfg.FullscreenHotkey, a.cfg.DataRoot
	vms := a.vm.lastVMs
	a.mu.Unlock()
	hotkey, _, err := host.ParseFullscreenHotkey(raw)
	if err != nil {
		hotkey, _, _ = host.ParseFullscreenHotkey(host.DefaultFullscreenHotkey)
	}
	var targets []host.IMETarget
	var cache fullscreenHotkeyTargetCache
	if enabled {
		cache = a.display.fullscreenTargets
		if cache.root != root {
			cache = fullscreenHotkeyTargetCache{root: root}
		}
		targets, cache.supported = a.fullscreenHotkeyTargets(vms, cache.supported)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cfg.DataRoot == root && a.cfg.FullscreenHotkeyEnabled == enabled && a.cfg.FullscreenHotkey == raw {
		a.display.fullscreenTargets = cache
		a.display.fullscreenHotkey.Sync(enabled, hotkey, targets, a.onFullscreenHotkey)
	}
}

func (a *App) fullscreenHotkeyTargets(vms []driver.VMListItem, cached map[fullscreenHotkeyVM]bool) ([]host.IMETarget, map[fullscreenHotkeyVM]bool) {
	a.mu.Lock()
	router := a.driverRouter
	a.mu.Unlock()
	var targets []host.IMETarget
	support := make(map[fullscreenHotkeyVM]bool, len(cached))
	for _, vm := range vms {
		if vm.State != "running" || vm.Headless {
			continue
		}
		if driver.IsHosted(vm.Capabilities) {
			if target, ok := displayctl.ResolveHostedTarget(a.baseCtx(), router, vm); ok {
				targets = append(targets, target)
			}
			continue
		}
		target, ok := displayctl.BuildLocalTarget(vm)
		if !ok {
			continue
		}
		key := fullscreenHotkeyVM{driverID: vm.DriverID, target: target}
		supported, known := cached[key]
		if !known {
			supported, known = a.fullscreenHotkeySupported(vm)
			if !known {
				continue
			}
		}
		support[key] = supported
		if supported {
			targets = append(targets, target)
		}
	}
	return targets, support
}

func (a *App) fullscreenHotkeySupported(vm driver.VMListItem) (supported, known bool) {
	// Only cache running details so a lookup that races startup can be retried.
	detail, err := a.resolveVMInfo(vm.DriverID, vm.Name)
	return detail.DriverData["graphics"] != "vmware-svga", err == nil && detail.State == "running"
}

func (a *App) onFullscreenHotkey(target host.IMETarget, hwnd uintptr) {
	a.mu.Lock()
	if a.display.inputShuttingDown || !a.cfg.FullscreenHotkeyEnabled {
		a.mu.Unlock()
		return
	}
	vms, router := append([]driver.VMListItem(nil), a.vm.lastVMs...), a.driverRouter
	a.mu.Unlock()
	if vm, ok := displayctl.MatchHotkeyTrigger(a.baseCtx(), router, vms, target, hwnd); ok {
		if _, err := a.ToggleVMFullscreen(vm.DriverID, vm.Name); err != nil {
			a.emitVMLogForDriver(vm.DriverID, vm.Name, err.Error())
		}
	}
}
