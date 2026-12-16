package app

import (
	"strings"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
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
		Hotkey:        effectiveFullscreenHotkey(a.cfg.FullscreenHotkey),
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
			canonical = effectiveFullscreenHotkey(cfg.FullscreenHotkey)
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

func effectiveFullscreenHotkey(raw string) string {
	_, canonical, err := host.ParseFullscreenHotkey(raw)
	if err != nil {
		return host.DefaultFullscreenHotkey
	}
	return canonical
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
	var targets []host.IMETarget
	support := make(map[fullscreenHotkeyVM]bool, len(cached))
	for _, vm := range vms {
		pid := vm.RunningPID()
		if pid == 0 || vm.Headless {
			continue
		}
		target := host.IMETarget{VMName: vm.Name, VMDir: vm.Dir, PID: uint32(pid)}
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
	for _, vm := range a.vm.lastVMs {
		if vm.Name != target.VMName || vm.Dir != target.VMDir || vm.RunningPID() == 0 || vm.RunningPID() != int(target.PID) {
			continue
		}
		a.mu.Unlock()
		if !host.IsForegroundDisplayWindow(hwnd, target.PID) {
			return
		}
		if _, err := a.ToggleVMFullscreen(vm.DriverID, target.VMName); err != nil {
			a.emitVMLogForDriver(vm.DriverID, target.VMName, err.Error())
		}
		return
	}
	a.mu.Unlock()
}
