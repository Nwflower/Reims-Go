package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/datamigrate"
	"github.com/Nwflower/reims-go/internal/dataroot"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	hostsvc "github.com/Nwflower/reims-go/internal/service/host"
	"github.com/Nwflower/reims-go/internal/version"
)

func (a *App) MigrateDataRoot(dir string) error {
	err := a.migrateDataRoot(dir, host.SyncQEMUASLR)
	if err == nil {
		return nil
	}
	a.emitLog("app", "Data folder migration failed: "+err.Error())
	var coded *i18n.CodedError
	var pathErr *os.PathError
	if !errors.As(err, &coded) && (errors.As(err, &pathErr) || errors.Is(err, os.ErrPermission)) {
		return errors.New(i18n.T(a.locale(), "err.dataroot.move_start"))
	}
	return err
}

func (a *App) migrateDataRoot(dir string, syncPolicy func(context.Context, string, string) error) error {
	loc := a.locale()
	var (
		taskID           string
		switched         bool
		prev             config.Config
		phase1VMs        []driver.VMInfo
		phase1ExtDrivers map[string][]string
		safeMode         bool
		roots            []string
		hadPlugins       bool
		needsReload      bool
	)

	// Phase 1: Validate preconditions and fence new operations by setting
	// migratingData=true BEFORE releasing selectionMu so plugin shutdown in
	// Phase 2 runs completely outside selectionMu, configMu, and OS file locks.
	preflightErr := func() error {
		if !a.selectionMu.TryLock() {
			return i18n.NewCodedError(loc, "E_DATAROOT_IN_USE", "err.dataroot.in_use", nil, nil)
		}
		defer a.selectionMu.Unlock()
		if err := a.requireWritableDataRoot(); err != nil {
			return err
		}
		dir = strings.TrimSpace(dir)
		if err := hostsvc.ValidateDataRoot(dir, loc); err != nil {
			return err
		}
		dir = filepath.Clean(dir)
		for _, key := range []string{"REIMS_GO_DATA_ROOT", "REIMS_CTL_CONFIG_DIR", "REIMS_CTL_DATA_DIR"} {
			if os.Getenv(key) != "" {
				return i18n.NewCodedError(loc, "E_DATAROOT_OVERRIDE", "err.dataroot.override", i18n.Vars{"name": key}, nil)
			}
		}
		if err := a.checkDataRootSwitch(loc); err != nil {
			return err
		}
		for _, task := range a.tasks.mgr.list() {
			if task.Status == TaskRunning {
				return i18n.NewCodedError(loc, "E_DATAROOT_BUSY_TASKS", "err.dataroot.busy_tasks", nil, nil)
			}
		}
		// Probe location/folder locks and live VM inventory before tearing down
		// plugins so preflight failures fail fast without disrupting plugins.
		vms, releaseProbe, err := a.beginDataRootMigration(dir)
		if err != nil {
			return err
		}
		releaseProbe()
		// Let an already-authorized preference write finish before taking the snapshot.
		a.configMu.Lock()
		a.mu.Lock()
		prev = *a.cfg
		safeMode = a.shell.launch.SafeMode
		quitting := a.shell.allowQuit || a.shell.quitMode != ""
		if !quitting {
			a.shell.migratingData = true
			a.shell.pluginsReloading = true
			a.bumpControlGenLocked()
			hadPlugins = a.pluginMgr != nil
		}
		a.mu.Unlock()
		a.configMu.Unlock()
		if quitting {
			return errors.New(i18n.T(loc, "quitInProgress"))
		}
		phase1VMs = vms
		phase1ExtDrivers = a.activeExternalGuestDrivers()
		roots = a.migrationVMRoots(prev.DataRoot, vms)
		a.ensureTaskEmitter()
		taskID = a.tasks.mgr.start("data-root-migrate", dir, "", nil)
		return nil
	}()
	if preflightErr != nil {
		return preflightErr
	}

	// Phase 2: Shut down plugins strictly OUTSIDE selectionMu, configMu, and OS
	// file locks so plugin OnDispose callbacks can never deadlock on them.
	if hadPlugins {
		needsReload = true
		a.shutdownPlugins()
	}

	// Phase 3: Re-acquire selectionMu and OS locks, re-verify migration
	// preconditions, relocate files, and release all locks before clearing
	// migratingData.
	err := func() error {
		a.selectionMu.Lock()
		defer a.selectionMu.Unlock()
		defer func() {
			a.mu.Lock()
			a.shell.migratingData = false
			a.mu.Unlock()
		}()

		release, err := a.lockMigrationTargets(loc, prev.DataRoot, dir)
		if err != nil {
			return err
		}
		defer release()
		if err := a.checkDataRootSwitchIgnoringTask(loc, taskID); err != nil {
			return err
		}
		ctx := a.baseCtx()
		unlockRuntime, err := rt.LockRuntimeTree(ctx, prev.RuntimesDir())
		if err != nil {
			return err
		}
		defer unlockRuntime()
		if err := rt.RecoverReplacementsLocked(prev.RuntimesDir()); err != nil {
			a.emitLog("app", fmt.Sprintf("Runtime replacement recovery warning before data migration: %v", err))
		}
		if err := rt.RefreshSelection(&prev); err != nil {
			return err
		}
		// Re-verify live source VM power state while holding the final
		// cross-process location/folder/runtime locks so a direct-start CLI
		// that ran during Phase 2 plugin shutdown cannot leave a running VM
		// behind during relocation.
		a.mu.Lock()
		svc := a.lifecycleSvc
		a.mu.Unlock()
		if svc != nil {
			if _, err := a.verifyStoppedVMsWithService(ctx, loc, svc); err != nil {
				return err
			}
		} else {
			if err := a.checkLiveMacOSVMsStopped(ctx, loc, &prev, phase1VMs); err != nil {
				return err
			}
			if err := a.checkExternalDriversStopped(ctx, loc, &prev, phase1ExtDrivers, safeMode); err != nil {
				return err
			}
		}
		var moveErr error
		switched, moveErr = datamigrate.Relocate(prev.DataRoot, dir, func() error {
			return a.activateMigratedDataRoot(ctx, &prev, dir, syncPolicy)
		}, func(done, total int64) {
			a.tasks.mgr.update(taskID, host.Update{Kind: host.KindProgress, Done: done, Total: total, Percent: percent(done, total)})
		}, roots...)
		return dataRootMoveError(loc, switched, moveErr)
	}()

	// Phase 4: Post-migration cache reset, plugin reload, and UI hooks run
	// strictly after selectionMu, location.lock, folder locks, and migratingData
	// have all been released.
	if switched {
		a.resetDataRootCaches()
	}
	if needsReload || switched {
		a.reloadPlugins()
	} else {
		a.mu.Lock()
		a.shell.pluginsReloading = false
		a.mu.Unlock()
	}
	a.syncFullscreenHotkeyTargets()
	a.syncAspectLockTargets()
	a.wakePoll()
	a.tasks.mgr.finish(taskID, "", err)
	a.emitStateChanged()
	return err
}

func (a *App) checkDataRootSwitchIgnoringTask(loc i18n.Locale, ignoreTaskID string) error {
	a.mu.Lock()
	for _, v := range a.vm.lastVMs {
		if v.State == "running" || v.State == "starting" || v.State == "stopping" || v.State == "suspending" || v.State == "resuming" {
			a.mu.Unlock()
			return i18n.NewCodedError(loc, "E_DATAROOT_BUSY_VMS", "err.dataroot.busy_vms", nil, nil)
		}
	}
	for _, tr := range a.vm.transitions {
		if tr != "" {
			a.mu.Unlock()
			return i18n.NewCodedError(loc, "E_DATAROOT_BUSY_VMS", "err.dataroot.busy_vms", nil, nil)
		}
	}
	a.mu.Unlock()
	for _, task := range a.tasks.mgr.list() {
		if task.Status == TaskRunning && task.ID != ignoreTaskID && task.Kind != "plugin" {
			return i18n.NewCodedError(loc, "E_DATAROOT_BUSY_TASKS", "err.dataroot.busy_tasks", nil, nil)
		}
	}
	return nil
}

func (a *App) migrationVMRoots(source string, vms []driver.VMInfo) []string {
	a.mu.Lock()
	mgr := a.pluginMgr
	a.mu.Unlock()
	var roots []string
	if mgr != nil {
		for _, declared := range mgr.Registry().DeclaredVMRoots() {
			roots = append(roots, declared...)
		}
	}
	for _, vm := range vms {
		if rel, ok := config.RelativeDataPath(source, vm.Directory); ok && rel != "." {
			roots = append(roots, rel)
		}
	}
	return roots
}

func (a *App) activateMigratedDataRoot(ctx context.Context, prev *config.Config, dir string, syncPolicy func(context.Context, string, string) error) error {
	next := *prev
	next.DataRoot = dir
	st := dataroot.OpenLocked(dir, version.Version)
	if st.ReadOnly {
		return dataroot.Error(i18n.EffectiveLocale(prev.Locale), st)
	}
	if err := datamigrate.PrepareRelocation(ctx, prev.DataRoot, &next); err != nil {
		return err
	}
	release, err := rt.LockSelection(ctx, next.RuntimesDir())
	if err != nil {
		return err
	}
	defer release()
	restore, err := a.moveDataRootASLR(ctx, prev, &next, true, syncPolicy)
	if err != nil {
		return err
	}
	if err := a.publishDataRoot(&next, st); err != nil {
		return errors.Join(err, restore())
	}
	a.updates.ready.Lock()
	if rel, ok := config.RelativeDataPath(prev.DataRoot, a.updates.ready.path); ok {
		a.updates.ready.path = filepath.Join(dir, rel)
	}
	a.updates.ready.Unlock()
	return nil
}

func dataRootMoveError(loc i18n.Locale, switched bool, err error) error {
	var coded *i18n.CodedError
	switch {
	case err == nil:
		return nil
	case switched:
		return i18n.NewCodedError(loc, "E_DATAROOT_CLEANUP", "err.dataroot.cleanup", nil, err)
	case errors.Is(err, datamigrate.ErrOverlappingRoots):
		return i18n.NewCodedError(loc, "E_DATAROOT_OVERLAP", "err.dataroot.overlap", nil, nil)
	case errors.Is(err, datamigrate.ErrTargetNotEmpty):
		return i18n.NewCodedError(loc, "E_DATAROOT_NOT_EMPTY", "err.dataroot.not_empty", nil, nil)
	case errors.Is(err, datamigrate.ErrSparseUnsupported):
		return i18n.NewCodedError(loc, "E_DATAROOT_SPARSE_UNSUPPORTED", "err.dataroot.sparse_unsupported", nil, err)
	case errors.As(err, &coded):
		return err
	default:
		return i18n.NewCodedError(loc, "E_DATAROOT_MOVE", "err.dataroot.move", nil, err)
	}
}
