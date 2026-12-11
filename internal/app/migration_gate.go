package app

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/datamigrate"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
)

func (a *App) lockMigrationTargets(loc i18n.Locale, source, target string) (func(), error) {
	releaseLocation, err := config.LockForMigration(loc)
	if err != nil {
		return nil, err
	}
	// Verify the pointer can be published before touching the destination.
	if err := writable(filepath.Dir(config.LocationPath())); err != nil {
		releaseLocation()
		return nil, err
	}
	busy := i18n.NewCodedError(loc, "E_DATAROOT_BUSY", "err.dataroot.in_use", nil, nil)
	releaseFolders, err := datamigrate.LockFolders(source, target, busy)
	if err != nil {
		releaseLocation()
		if errors.Is(err, datamigrate.ErrOverlappingRoots) || errors.Is(err, datamigrate.ErrTargetNotEmpty) {
			err = dataRootMoveError(loc, false, err)
		}
		return nil, err
	}
	return func() {
		releaseFolders()
		releaseLocation()
	}, nil
}

func (a *App) verifyStoppedVMsForMigration(loc i18n.Locale) ([]driver.VMInfo, error) {
	svc, err := a.requireLifecycleService()
	if err != nil {
		return nil, i18n.NewCodedError(loc, "E_DATAROOT_VM_INVENTORY", "err.dataroot.inventory", nil, err)
	}
	ctx, cancel := context.WithTimeout(a.baseCtx(), quitVMTimeout)
	defer cancel()
	vms, err := svc.List(ctx)
	if err != nil {
		return nil, i18n.NewCodedError(loc, "E_DATAROOT_VM_INVENTORY", "err.dataroot.inventory", nil, err)
	}
	for _, vm := range vms {
		if vm.State != "stopped" {
			return nil, i18n.NewCodedError(loc, "E_DATAROOT_BUSY_VMS", "err.dataroot.vm_not_stopped", i18n.Vars{"name": vm.Name}, nil)
		}
	}
	return vms, nil
}

func (a *App) beginDataRootMigration(target string) ([]driver.VMInfo, func(), error) {
	loc := a.locale()
	release, err := a.lockMigrationTargets(loc, a.currentDataRoot(), target)
	if err != nil {
		return nil, nil, err
	}
	if err := a.checkDataRootSwitch(loc); err != nil {
		release()
		return nil, nil, err
	}
	vms, err := a.verifyStoppedVMsForMigration(loc)
	if err != nil {
		release()
		return nil, nil, err
	}
	return vms, release, nil
}
