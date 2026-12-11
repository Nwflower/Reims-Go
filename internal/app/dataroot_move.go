package app

import (
	"context"
	"errors"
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
		taskID   string
		switched bool
	)
	err := func() error {
		if !a.selectionMu.TryLock() {
			return i18n.NewCodedError(loc, "E_DATAROOT_IN_USE", "err.dataroot.in_use", nil, nil)
		}
		defer a.selectionMu.Unlock()
		if err := a.requireWritableDataRoot(); err != nil {
			return err
		}
		dir = strings.TrimSpace(dir)
		if err := validateDataRoot(dir, loc); err != nil {
			return err
		}
		dir = filepath.Clean(dir)
		for _, key := range []string{"REIMS_GO_DATA_ROOT", "REIMS_CTL_CONFIG_DIR", "REIMS_CTL_DATA_DIR"} {
			if os.Getenv(key) != "" {
				return i18n.NewCodedError(loc, "E_DATAROOT_OVERRIDE", "err.dataroot.override", i18n.Vars{"name": key}, nil)
			}
		}
		vms, release, err := a.beginDataRootMigration(dir)
		if err != nil {
			return err
		}
		// Keep migratingData=true until location.lock and folder locks are
		// released (LIFO: unlockRuntime -> release -> clear migratingData ->
		// unlock selectionMu), then reload plugins outside all locks.
		defer func() {
			a.mu.Lock()
			a.shell.migratingData = false
			a.mu.Unlock()
		}()
		defer release()
		// Let an already-authorized preference write finish before taking the snapshot.
		a.configMu.Lock()
		a.mu.Lock()
		prev := *a.cfg
		quitting := a.shell.allowQuit || a.shell.quitMode != ""
		a.shell.migratingData = !quitting
		a.mu.Unlock()
		a.configMu.Unlock()
		if quitting {
			return errors.New(i18n.T(loc, "quitInProgress"))
		}
		ctx := a.baseCtx()
		unlockRuntime, err := rt.LockRuntimeTree(ctx, prev.RuntimesDir())
		if err != nil {
			return err
		}
		defer unlockRuntime()
		if err := rt.RefreshSelection(&prev); err != nil {
			return err
		}
		roots := a.migrationVMRoots(prev.DataRoot, vms)
		for _, task := range a.tasks.mgr.list() {
			if task.Status == TaskRunning {
				return i18n.NewCodedError(loc, "E_DATAROOT_BUSY_TASKS", "err.dataroot.busy_tasks", nil, nil)
			}
		}
		a.ensureTaskEmitter()
		taskID = a.tasks.mgr.start("data-root-migrate", dir, "", nil)
		// Sidecars can keep files open or write settings even with every guest stopped.
		a.mu.Lock()
		hasPlugins := a.pluginMgr != nil
		a.mu.Unlock()
		if hasPlugins {
			a.shutdownPlugins()
		}
		var moveErr error
		switched, moveErr = datamigrate.Relocate(prev.DataRoot, dir, func() error {
			return a.activateMigratedDataRoot(ctx, &prev, dir, syncPolicy)
		}, func(done, total int64) {
			a.tasks.mgr.update(taskID, host.Update{Kind: host.KindProgress, Done: done, Total: total, Percent: percent(done, total)})
		}, roots...)
		return dataRootMoveError(loc, switched, moveErr)
	}()

	// Post-migration cache reset, plugin reload, and UI hooks run strictly after
	// selectionMu, location.lock, folder locks, and migratingData have cleared.
	if taskID != "" {
		if switched {
			a.resetDataRootCaches()
		}
		a.reloadPlugins()
		a.syncFullscreenHotkeyTargets()
		a.syncAspectLockTargets()
		a.wakePoll()
		a.tasks.mgr.finish(taskID, "", err)
		a.emitStateChanged()
	}
	return err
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
