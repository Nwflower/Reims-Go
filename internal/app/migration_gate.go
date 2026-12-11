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
		if vm.State != "stopped" {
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

// activeExternalGuestDriverPluginIDs snapshots every enabled external plugin
// that declares at least one guest driver before Phase 2 tears down plugins,
// so Phase 3 fails closed if any of those drivers cannot be reloaded later.
func (a *App) activeExternalGuestDriverPluginIDs() []string {
	a.mu.Lock()
	mgr := a.pluginMgr
	a.mu.Unlock()
	if mgr == nil || mgr.Registry() == nil {
		return nil
	}
	var ids []string
	for _, info := range mgr.Registry().List() {
		if info.Source == plugin.SourceBuiltin || info.Source == plugin.SourceBundled {
			continue
		}
		if info.Enabled && len(mgr.Registry().DeclaredDriverIDs(info.ID)) > 0 {
			ids = append(ids, info.ID)
		}
	}
	return ids
}

// checkExternalDriversStopped re-verifies live VM power state for installed
// third-party external guest-driver plugins while Phase 3 holds the final
// cross-process migration locks. It boots an isolated ephemeral plugin manager
// with no App callbacks (so no App locks can ever be acquired), filters out
// non-driver external plugins before the first Reconcile via ExternalFilter,
// verifies every required/enabled external driver reloads and activates cleanly,
// checks that every VM is stopped, and closes all ephemeral sidecars before
// returning so no file handles linger during Relocate.
func (a *App) checkExternalDriversStopped(ctx context.Context, loc i18n.Locale, cfg *config.Config, requiredPluginIDs []string, safeMode bool) error {
	if cfg == nil || cfg.DataRoot == "" {
		return nil
	}
	if safeMode && len(requiredPluginIDs) == 0 {
		return nil
	}
	layout := plugin.NewPluginsLayout(cfg.DataRoot)
	if _, err := os.Stat(layout.StatePath()); errors.Is(err, os.ErrNotExist) {
		if len(requiredPluginIDs) > 0 {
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
			GetConfig: func() config.Config { return cfgCopy },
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

	extDriverSet := make(map[string]bool)
	for _, info := range tmpMgr.Registry().List() {
		if info.Source == plugin.SourceBuiltin || info.Source == plugin.SourceBundled {
			continue
		}
		if info.Enabled && len(tmpMgr.Registry().DeclaredDriverIDs(info.ID)) > 0 {
			extDriverSet[info.ID] = true
		}
	}
	// Fail closed if any external guest driver observed in Phase 1 disappeared
	// or was skipped by LoadExternal (e.g. corrupt manifest or unreadable binary).
	for _, pid := range requiredPluginIDs {
		if !extDriverSet[pid] {
			return i18n.NewCodedError(loc, "E_DATAROOT_VM_INVENTORY", "err.dataroot.inventory", nil,
				errors.New("external guest driver "+pid+" could not be reloaded during Phase 3 migration verification"))
		}
	}
	if len(extDriverSet) == 0 {
		return nil
	}
	tmpMgr.Registry().Reconcile(ctx)
	for pid := range extDriverSet {
		if st := tmpMgr.Registry().StateOf(pid); st != plugin.StateActive {
			return i18n.NewCodedError(loc, "E_DATAROOT_VM_INVENTORY", "err.dataroot.inventory", nil,
				errors.New("external guest driver "+pid+" could not be verified (state: "+string(st)+")"))
		}
	}
	svc := vmlifecycle.New(tmpMgr.Registry(), router, nil)
	_, err = a.verifyStoppedVMsWithService(ctx, loc, svc)
	return err
}
