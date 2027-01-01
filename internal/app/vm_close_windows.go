//go:build windows

package app

import (
	"cmp"
	"strings"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	vmsvc "github.com/Nwflower/reims-go/internal/service/vm"
	"github.com/Nwflower/reims-go/internal/tray"
)

func (a *App) confirmVMWindowClose(name string) {
	ctx := a.baseCtx()
	rows, err := recheckVMs(a, ctx)
	ref, pid := vmsvc.CloseTarget(rows, name)
	if err != nil || pid <= 0 {
		return
	}
	owner := host.ProcessDisplayWindow(uint32(pid))
	if owner == 0 {
		return
	}
	vm, err := a.resolveVMInfo(ref.DriverID, ref.Name)
	if err != nil {
		return
	}
	if _, pending := a.shell.vmClosePrompts.LoadOrStore(ref.Key(), struct{}{}); pending {
		return
	}
	a.mu.Lock()
	loc, theme := i18n.EffectiveLocale(a.cfg.Locale), a.shell.themeMode
	a.mu.Unlock()
	label := cmp.Or(strings.TrimSpace(a.getVMNote(ref.DriverID, ref.Name)), ref.Name)
	choice, err := host.ConfirmVMClose(ctx, owner, label, loc, theme, driver.HasCapability(vm.Capabilities, driver.CapSuspend), vm.DriverData["fyrun_q35"] == true)
	a.shell.vmClosePrompts.Delete(ref.Key())
	if err != nil {
		a.emitVMLogForDriver(ref.DriverID, ref.Name, err.Error())
		return
	}
	if choice == host.VMCloseCancel {
		return
	}
	rows, err = recheckVMs(a, ctx)
	if _, current := vmsvc.CloseTarget(rows, name); err != nil || current != pid {
		return
	}
	action := tray.ActStop
	if choice == host.VMCloseSuspend {
		action = tray.ActSuspend
	} else if choice == host.VMCloseForce {
		action = tray.ActForceStop
	}
	a.trayVMAction(ref.DriverID, ref.Name, action)
}
