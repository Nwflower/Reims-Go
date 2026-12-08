package app

import (
	"context"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
)

func (a *App) beginDataRootMigration() ([]driver.VMInfo, func(), error) {
	loc := a.locale()
	release, err := config.LockForMigration(loc)
	if err != nil {
		return nil, nil, err
	}
	if err := a.checkDataRootSwitch(loc); err != nil {
		release()
		return nil, nil, err
	}
	a.mu.Lock()
	svc := a.lifecycleSvc
	a.mu.Unlock()
	if svc == nil {
		release()
		return nil, nil, i18n.NewCodedError(loc, "E_DATAROOT_VM_INVENTORY", "err.dataroot.inventory", nil, nil)
	}
	ctx, cancel := context.WithTimeout(a.baseCtx(), quitVMTimeout)
	defer cancel()
	vms, err := svc.List(ctx)
	if err != nil {
		release()
		return nil, nil, i18n.NewCodedError(loc, "E_DATAROOT_VM_INVENTORY", "err.dataroot.inventory", nil, err)
	}
	for _, vm := range vms {
		if vm.State != "stopped" {
			release()
			return nil, nil, i18n.NewCodedError(loc, "E_DATAROOT_BUSY_VMS", "err.dataroot.vm_not_stopped", i18n.Vars{"name": vm.Name}, nil)
		}
	}
	return vms, release, nil
}
