package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/datamigrate"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
	vmlifecycle "github.com/Nwflower/reims-go/internal/lifecycle"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
	hostsvc "github.com/Nwflower/reims-go/internal/service/host"
)

func (a *App) lockMigrationTargets(loc i18n.Locale, source, target string) (func(), error) {
	releaseLocation, err := config.LockForMigration(loc)
	if err != nil {
		return nil, err
	}
	// Verify the pointer can be published before touching the destination.
	if err := hostsvc.CheckWritable(filepath.Dir(config.LocationPath())); err != nil {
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

func (a *App) verifyStoppedVMsWithService(ctx context.Context, loc i18n.Locale, svc *vmlifecycle.Service) ([]driver.VMInfo, error) {
	if svc == nil {
		return nil, i18n.NewCodedError(loc, "E_DATAROOT_VM_INVENTORY", "err.dataroot.inventory", nil, nil)
	}
	listCtx, cancel := context.WithTimeout(ctx, quitVMTimeout)
	defer cancel()
	vms, err := svc.List(listCtx)
	if err != nil {
		return nil, i18n.NewCodedError(loc, "E_DATAROOT_VM_INVENTORY", "err.dataroot.inventory", nil, err)
	}
	for _, vm := range vms {
		if vm.State != "stopped" || (vm.DriverID == driver.BuiltinReimsMacOSDriverID && macOSBusy(vm.Directory)) {
			return nil, i18n.NewCodedError(loc, "E_DATAROOT_BUSY_VMS", "err.dataroot.vm_not_stopped", i18n.Vars{"name": vm.Name}, nil)
		}
	}
	return vms, nil
}

func (a *App) verifyStoppedVMsForMigration(loc i18n.Locale) ([]driver.VMInfo, error) {
	svc, err := a.requireLifecycleService()
	if err != nil {
		return nil, i18n.NewCodedError(loc, "E_DATAROOT_VM_INVENTORY", "err.dataroot.inventory", nil, err)
	}
	return a.verifyStoppedVMsWithService(a.baseCtx(), loc, svc)
}

func (a *App) beginDataRootMigration(target string) ([]driver.VMInfo, func(), error) {
	loc := a.locale()
	release, err := a.lockMigrationTargets(loc, a.currentDataRoot(), target)
	if err != nil {
		return nil, nil, err
	}
	if err := a.checkDataRootSwitch(loc, ""); err != nil {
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

// activeExternalGuestDrivers snapshots every enabled external plugin ID and
// its declared guest driver IDs purely from in-memory registry metadata (no
// sidecar RPCs, safe to call while holding selectionMu) before Phase 2 tears
// down plugins, so Phase 3 fails closed if any plugin or driver ID disappears.
func (a *App) activeExternalGuestDrivers() map[string][]string {
	a.mu.Lock()
	mgr := a.pluginMgr
	a.mu.Unlock()
	if mgr == nil || mgr.Registry() == nil {
		return nil
	}
	return mgr.Registry().ExternalGuestDriverSnapshot()
}

// checkExternalDriversStopped re-verifies live VM power state for installed
// third-party external guest-driver plugins while Phase 3 holds the final
// cross-process migration locks. It boots an isolated ephemeral plugin manager
// with no App callbacks (so no App locks can ever be acquired), filters out
// non-driver external plugins before the first Reconcile via ExternalFilter,
// verifies every required (pluginID, driverID) pair from Phase 1 reloads and
// activates cleanly, checks that every VM is stopped, and closes all ephemeral
// sidecars before returning so no file handles linger during Relocate.
func (a *App) checkExternalDriversStopped(ctx context.Context, loc i18n.Locale, cfg *config.Config, requiredDrivers map[string][]string, safeMode bool) error {
	if cfg == nil || cfg.DataRoot == "" {
		return nil
	}
	if safeMode && len(requiredDrivers) == 0 {
		return nil
	}
	layout := plugin.NewPluginsLayout(cfg.DataRoot)
	if _, err := os.Stat(layout.StatePath()); errors.Is(err, os.ErrNotExist) {
		if len(requiredDrivers) > 0 {
			return i18n.NewCodedError(loc, "E_DATAROOT_VM_INVENTORY", "err.dataroot.inventory", nil,
				errors.New("external guest driver state missing during Phase 3 migration verification"))
		}
		return nil
	}
	cfgCopy := *cfg
	tmpMgr, router, err := builtin.BootstrapKernel(builtin.KernelBootstrapOptions{
		DataRoot: cfgCopy.DataRoot,
		SafeMode: safeMode,
		LocaleFn: func() i18n.Locale { return loc },
		ExternalFilter: func(man plugin.Manifest) bool {
			return len(man.Contributes.GuestDrivers) > 0
		},
		Callbacks: builtin.HostCallbacks{
			NewComputerUseService:  newComputerUseService,
			ResolveConsoleEndpoint: resolveFyRunConsole,
			GetConfig:              func() config.Config { return cfgCopy },
		},
		StrictRegister: true,
	})
	if err != nil {
		return i18n.NewCodedError(loc, "E_DATAROOT_VM_INVENTORY", "err.dataroot.inventory", nil, err)
	}
	defer func() {
		tmpMgr.MarkBootComplete()
		tmpMgr.Close()
	}()

	extDrivers := tmpMgr.Registry().ExternalGuestDriverSnapshot()
	// Fail closed if any (pluginID, driverID) observed in Phase 1 disappeared,
	// was skipped by LoadExternal, or had its guestDrivers manifest altered.
	for pid, reqDriverIDs := range requiredDrivers {
		loadedDriverIDs, ok := extDrivers[pid]
		if !ok {
			return i18n.NewCodedError(loc, "E_DATAROOT_VM_INVENTORY", "err.dataroot.inventory", nil,
				errors.New("external guest driver plugin "+pid+" could not be reloaded during Phase 3 migration verification"))
		}
		loadedSet := make(map[string]bool, len(loadedDriverIDs))
		for _, did := range loadedDriverIDs {
			loadedSet[did] = true
		}
		for _, did := range reqDriverIDs {
			if !loadedSet[did] {
				return i18n.NewCodedError(loc, "E_DATAROOT_VM_INVENTORY", "err.dataroot.inventory", nil,
					errors.New("external guest driver "+did+" (plugin "+pid+") missing during Phase 3 migration verification"))
			}
		}
	}
	if len(extDrivers) == 0 {
		return nil
	}
	// Fail closed before Reconcile if two enabled external plugins declare the
	// same guestDriver ID (registration collision could shadow an active driver).
	declaredOwner := make(map[string]string)
	for pid, driverIDs := range extDrivers {
		for _, did := range driverIDs {
			if prevOwner, dup := declaredOwner[did]; dup && prevOwner != pid {
				return i18n.NewCodedError(loc, "E_DATAROOT_VM_INVENTORY", "err.dataroot.inventory", nil,
					errors.New("external guest driver "+did+" claimed by multiple plugins ("+prevOwner+", "+pid+") during Phase 3 migration verification"))
			}
			declaredOwner[did] = pid
		}
	}
	tmpMgr.Registry().Reconcile(ctx)
	for pid, driverIDs := range extDrivers {
		if st := tmpMgr.Registry().StateOf(pid); st != plugin.StateActive {
			return i18n.NewCodedError(loc, "E_DATAROOT_VM_INVENTORY", "err.dataroot.inventory", nil,
				errors.New("external guest driver "+pid+" could not be verified (state: "+string(st)+")"))
		}
		for _, did := range driverIDs {
			owner, ok := tmpMgr.Registry().GuestDriverOwner(did)
			if !ok || owner != pid {
				return i18n.NewCodedError(loc, "E_DATAROOT_VM_INVENTORY", "err.dataroot.inventory", nil,
					errors.New("external guest driver "+did+" registration owner mismatch in Phase 3 (got "+owner+", want "+pid+")"))
			}
		}
	}
	svc := vmlifecycle.New(tmpMgr.Registry(), router, nil)
	_, err = a.verifyStoppedVMsWithService(ctx, loc, svc)
	return err
}
