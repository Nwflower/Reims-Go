// Package displayctl coordinates hosted native-display lookup, hotkey target
// verification, and fullscreen/focus routing on behalf of desktop and native
// mode entrypoints without growing internal/app (D1, D3).
package displayctl

import (
	"context"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
)

// EffectiveHotkey returns the canonical configured hotkey, falling back to
// host.DefaultFullscreenHotkey when raw is empty or invalid.
func EffectiveHotkey(raw string) string {
	_, canonical, err := host.ParseFullscreenHotkey(raw)
	if err != nil {
		return host.DefaultFullscreenHotkey
	}
	return canonical
}

// BuildLocalTarget builds a hotkey target with process creation time for a
// host-managed (non-hosted) running VM.
func BuildLocalTarget(vm driver.VMListItem) (host.IMETarget, bool) {
	pid := vm.RunningPID()
	if pid == 0 {
		return host.IMETarget{}, false
	}
	ct, _ := host.ProcessCreateTime(uint32(pid))
	return host.IMETarget{
		VMName:     vm.Name,
		VMDir:      vm.Dir,
		PID:        uint32(pid),
		DriverID:   vm.DriverID,
		CreateTime: ct,
	}, true
}

// ResolveHostedTarget resolves a verified hotkey target for a running hosted VM
// that advertises instance-level CapNativeDisplay. Requires non-zero DisplayPID,
// SessionGen, and a ProcessCreateTime matching the live OS process (never
// backfilling missing creation time or accepting unverified plugin PIDs).
func ResolveHostedTarget(ctx context.Context, router *driver.Router, vm driver.VMListItem) (host.IMETarget, bool) {
	if router == nil || vm.State != "running" || vm.Headless || !driver.HasCapability(vm.Capabilities, driver.CapNativeDisplay) {
		return host.IMETarget{}, false
	}
	drv, err := router.DriverByID(vm.DriverID)
	if err != nil {
		return host.IMETarget{}, false
	}
	nd, ok := driver.NativeDisplayDriverOf(drv)
	if !ok {
		return host.IMETarget{}, false
	}
	qCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	state, err := nd.DisplayState(qCtx, vm.Name)
	if err != nil || state.DisplayPID == 0 || state.SessionGen == 0 || state.ProcessCreateTime == 0 {
		return host.IMETarget{}, false
	}
	curCT, ok := host.ProcessCreateTime(state.DisplayPID)
	if !ok || curCT != state.ProcessCreateTime {
		return host.IMETarget{}, false
	}
	return host.IMETarget{
		VMName:     vm.Name,
		VMDir:      vm.Dir,
		PID:        state.DisplayPID,
		DriverID:   vm.DriverID,
		SessionGen: state.SessionGen,
		CreateTime: state.ProcessCreateTime,
	}, true
}

// MatchHotkeyTrigger verifies that target still owns the foreground display
// window hwnd without PID reuse or session generation drift.
func MatchHotkeyTrigger(ctx context.Context, router *driver.Router, vms []driver.VMListItem, target host.IMETarget, hwnd uintptr) (driver.VMListItem, bool) {
	return matchHotkeyTriggerWithForeground(ctx, router, vms, target, hwnd, host.IsForegroundDisplayWindow)
}

func matchHotkeyTriggerWithForeground(
	ctx context.Context,
	router *driver.Router,
	vms []driver.VMListItem,
	target host.IMETarget,
	hwnd uintptr,
	isForeground func(uintptr, uint32) bool,
) (driver.VMListItem, bool) {
	if target.PID == 0 {
		return driver.VMListItem{}, false
	}
	if target.CreateTime != 0 {
		curCT, ok := host.ProcessCreateTime(target.PID)
		if !ok || curCT != target.CreateTime {
			return driver.VMListItem{}, false
		}
	}
	for _, vm := range vms {
		if vm.State != "running" || vm.Headless || vm.Name != target.VMName || vm.Dir != target.VMDir {
			continue
		}
		if target.DriverID != "" && driver.CanonicalDriverID(vm.DriverID) != driver.CanonicalDriverID(target.DriverID) {
			continue
		}
		if driver.IsHosted(vm.Capabilities) {
			if target.SessionGen == 0 || target.CreateTime == 0 {
				continue
			}
			resolved, ok := ResolveHostedTarget(ctx, router, vm)
			if !ok || resolved.PID != target.PID || resolved.SessionGen != target.SessionGen || resolved.CreateTime != target.CreateTime {
				continue
			}
		} else if vm.RunningPID() == 0 || vm.RunningPID() != int(target.PID) {
			continue
		}
		if !isForeground(hwnd, target.PID) {
			return driver.VMListItem{}, false
		}
		return vm, true
	}
	return driver.VMListItem{}, false
}

// ToggleHostedFullscreen toggles fullscreen via NativeDisplayDriver when vm
// carries instance-level CapNativeDisplay. handled is false when the VM/driver
// does not support hosted native display.
func ToggleHostedFullscreen(ctx context.Context, router *driver.Router, vm driver.VMInfo) (fullscreen bool, handled bool, err error) {
	if router == nil || !driver.HasCapability(vm.Capabilities, driver.CapNativeDisplay) {
		return false, false, nil
	}
	drv, err := router.DriverByID(vm.DriverID)
	if err != nil {
		return false, false, nil
	}
	nd, ok := driver.NativeDisplayDriverOf(drv)
	if !ok {
		return false, false, nil
	}
	opCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	state, err := nd.DisplayState(opCtx, vm.Name)
	if err != nil {
		return false, true, err
	}
	fs, err := nd.SetFullscreen(opCtx, vm.Name, !state.Fullscreen)
	return fs, true, err
}

// FocusHostedDisplay focuses a hosted VM's native display window or driver
// viewer when the instance advertises CapNativeDisplay or CapWindow.
func FocusHostedDisplay(ctx context.Context, router *driver.Router, info driver.VMInfo) (handled bool, err error) {
	if router == nil {
		return false, nil
	}
	drv, err := router.DriverByID(info.DriverID)
	if err != nil {
		return false, nil
	}
	if driver.HasCapability(info.Capabilities, driver.CapNativeDisplay) {
		if nd, ok := driver.NativeDisplayDriverOf(drv); ok {
			opCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			return true, nd.FocusDisplay(opCtx, info.Name)
		}
	}
	if driver.HasCapability(info.Capabilities, driver.CapWindow) {
		if info.State != "running" {
			return true, driver.ErrVMNotRunning
		}
		wd, ok := driver.WindowDriverOf(drv)
		if !ok {
			return false, nil
		}
		opCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		return true, wd.ShowWindow(opCtx, info.Name)
	}
	return false, nil
}
