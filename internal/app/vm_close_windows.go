//go:build windows

package app

import (
	"slices"
	"strings"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/tray"
)

func (a *App) confirmVMWindowClose(name string) {
	if _, pending := a.shell.vmClosePrompts.LoadOrStore(name, struct{}{}); pending {
		return
	}
	defer a.shell.vmClosePrompts.Delete(name)
	ctx := a.baseCtx()
	pid := a.cachedVMPID(name)
	if vm, ok := a.polledVMForDriver(driver.BuiltinReimsMacOSDriverID, name); ok {
		if live := liveFyRunPID(vm.Dir); live > 0 {
			pid = live
		}
	}
	owner := host.ProcessDisplayWindow(uint32(pid))
	if owner == 0 {
		pid = a.findRunningVMPID(ctx, name)
		owner = host.ProcessDisplayWindow(uint32(pid))
	}
	if owner == 0 {
		a.emitVMLog(name, "Could not locate the VM display window for close confirmation")
		return
	}
	a.mu.Lock()
	loc := i18n.EffectiveLocale(a.cfg.Locale)
	theme := a.shell.themeMode
	a.mu.Unlock()

	ref := driver.NewVMRef("", name)
	canSuspend, gpuBlocked := false, false
	if vm, err := a.resolveVMInfo("", name); err == nil {
		ref = vm.Ref()
		canSuspend = slices.Contains(vm.Capabilities, driver.CapSuspend)
		gpuBlocked = vm.DriverData["fyrun_q35"] == true && !canSuspend
	}
	label := strings.TrimSpace(a.getVMNote(ref.DriverID, ref.Name))
	if label == "" {
		label = ref.Name
	}
	choice, err := host.ConfirmVMClose(ctx, owner, label, loc, theme, canSuspend, gpuBlocked)
	if err != nil {
		a.emitVMLogForDriver(ref.DriverID, ref.Name, err.Error())
		return
	}
	if choice == host.VMCloseCancel {
		return
	}
	vms, err := recheckVMs(a, ctx)
	if err != nil {
		a.emitVMLogForDriver(ref.DriverID, ref.Name, err.Error())
		return
	}
	if current := runningPIDByName(vms, ref.Name); current == 0 || current != pid {
		return
	}
	if choice == host.VMCloseSuspend {
		a.trayVMAction(ref.DriverID, ref.Name, tray.ActSuspend)
	} else {
		a.trayVMAction(ref.DriverID, ref.Name, tray.ActStop)
	}
}
