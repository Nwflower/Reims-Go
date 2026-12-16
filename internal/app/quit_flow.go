package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
	vmlifecycle "github.com/Nwflower/reims-go/internal/lifecycle"
	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

func (a *App) beginVMStart() (func(), error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.beginVMStartLocked()
}

func (a *App) beginVMStartGuarded(guard *controlResumeGuard) (func(), error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if guard != nil {
		if err := a.verifyControlResumeGuardLocked(guard); err != nil {
			return nil, err
		}
	}
	return a.beginVMStartLocked()
}

func (a *App) beginVMCreate() (context.Context, func(), error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	release, err := a.beginVMStartLocked()
	if err != nil {
		return nil, nil, err
	}
	// Register before unlocking so quit can cancel even a create still in validation.
	if a.vm.createCtx == nil {
		a.vm.createCtx, a.vm.cancelCreates = context.WithCancel(a.baseCtx())
	}
	return a.vm.createCtx, release, nil
}

func (a *App) beginVMStartLocked() (func(), error) {
	if a.shell.quitMode != "" || a.shell.allowQuit {
		return nil, errors.New(i18n.T(a.cfg.Locale, "quitInProgress"))
	}
	if err := a.requireWritableDataRootLocked(); err != nil {
		return nil, err
	}
	release, err := config.LockForUse(a.cfg.Locale)
	if err != nil {
		return nil, err
	}
	a.vm.starts.Add(1)
	return func() {
		release()
		a.vm.starts.Done()
	}, nil
}

// QuitApp exits the desktop app and leaves its guests running.
func (a *App) QuitApp() {
	_ = a.quitApp(false)
}

// finishUpdateQuit atomically transitions a reserved "update" quit into a real
// app exit so a data-root migration cannot start in between and block shutdown.
func (a *App) finishUpdateQuit() {
	a.mu.Lock()
	if a.shell.quitMode == "update" {
		a.shell.quitMode = ""
	}
	if a.shell.allowQuit || a.shell.quitMode != "" {
		a.mu.Unlock()
		return
	}
	if a.vm.cancelCreates != nil {
		a.vm.cancelCreates()
		a.vm.createCtx, a.vm.cancelCreates = nil, nil
	}
	a.shell.allowQuit = true
	a.mu.Unlock()
	if a.ctx != nil {
		wailsRuntime.Quit(a.ctx)
	}
}

// ForceQuitApp powers off all running guests before exiting.
func (a *App) ForceQuitApp() error {
	return a.quitApp(true)
}

func (a *App) quitApp(force bool) error {
	a.mu.Lock()
	if a.shell.migratingData {
		err := a.requireWritableDataRootLocked()
		a.mu.Unlock()
		return err
	}
	if a.shell.allowQuit || a.shell.quitMode != "" {
		a.mu.Unlock()
		return nil
	}
	if a.vm.cancelCreates != nil {
		a.vm.cancelCreates()
		a.vm.createCtx, a.vm.cancelCreates = nil, nil
	}
	if force {
		a.shell.quitMode = "force"
		a.mu.Unlock()
		a.emitStateChanged()
		a.vm.starts.Wait()
		err := a.forceStopRunningVMs(a.baseCtx())
		a.mu.Lock()
		if err != nil {
			a.shell.quitMode = ""
			a.mu.Unlock()
			a.emitStateChanged()
			return err
		}
	}
	a.shell.allowQuit = true
	a.mu.Unlock()
	if a.ctx != nil {
		wailsRuntime.Quit(a.ctx)
	}
	return nil
}

// lifecycleServiceForForceQuit returns an active lifecycle service for force
// quit even while plugins are reloading or the data folder is marked read-only.
// If a plugin reload is currently rebuilding the service, it waits bounded by
// ctx for either publication of lifecycleSvc or release of pluginLifecycleMu
// so a stalled reload never wedges ForceQuitApp indefinitely.
func (a *App) lifecycleServiceForForceQuit(ctx context.Context) (*vmlifecycle.Service, error) {
	a.mu.Lock()
	svc := a.lifecycleSvc
	reloading := a.shell.pluginsReloading
	shuttingDown := a.shell.shuttingDown
	a.mu.Unlock()
	if svc != nil {
		return svc, nil
	}
	if reloading && !shuttingDown {
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
	waitReload:
		for {
			if a.shell.pluginLifecycleMu.TryLock() {
				a.shell.pluginLifecycleMu.Unlock()
				a.mu.Lock()
				svc = a.lifecycleSvc
				a.mu.Unlock()
				if svc != nil {
					return svc, nil
				}
				break waitReload
			}
			select {
			case <-ctx.Done():
				return nil, &ServiceUnavailableError{Service: "driver lifecycle", Reason: "reloading"}
			case <-ticker.C:
				a.mu.Lock()
				svc = a.lifecycleSvc
				reloading = a.shell.pluginsReloading
				shuttingDown = a.shell.shuttingDown
				a.mu.Unlock()
				if svc != nil {
					return svc, nil
				}
				if !reloading || shuttingDown {
					break waitReload
				}
			}
		}
	}
	return a.requireLifecycleService()
}

func (a *App) forceStopRunningVMs(ctx context.Context) error {
	a.mu.Lock()
	cfg := *a.cfg
	a.mu.Unlock()
	loc := i18n.EffectiveLocale(cfg.Locale)
	list := func(ctx context.Context) ([]driver.VMListItem, error) {
		svc, err := a.lifecycleServiceForForceQuit(ctx)
		if errors.Is(err, ErrServiceUnavailable) {
			// A fresh installation can quit before its first runtime is installed.
			_, registryErr := os.Stat(filepath.Join(cfg.XDGConfigDir(), "reims-ctl", "vms.toml"))
			dirs, dirErr := os.ReadDir(filepath.Join(cfg.XDGDataDir(), "reims-ctl", "vms"))
			if os.IsNotExist(registryErr) && (os.IsNotExist(dirErr) || (dirErr == nil && len(dirs) == 0)) {
				return nil, nil
			}
		}
		if err != nil {
			return nil, err
		}
		return listVMsWithService(ctx, svc)
	}
	return stopListedVMs(ctx, loc, list, func(ctx context.Context, vm driver.VMListItem) error {
		svc, err := a.lifecycleServiceForForceQuit(ctx)
		if err != nil {
			return err
		}
		return a.stopVMWithService(ctx, svc, vm.DriverID, vm.Name, true)
	})
}

const quitVMTimeout = 10 * time.Second

func stopListedVMs(ctx context.Context, loc i18n.Locale, list func(context.Context) ([]driver.VMListItem, error), stop func(context.Context, driver.VMListItem) error) error {
	stopped := make(map[string]bool)
	for {
		listCtx, cancel := context.WithTimeout(ctx, quitVMTimeout)
		vms, err := list(listCtx)
		cancel()
		if err != nil {
			return err
		}
		var next *driver.VMListItem
		for i := range vms {
			vm := vms[i]
			if vm.State == "running" {
				key := vmKeyForDriver(vm.DriverID, vm.Name)
				if stopped[key] {
					return errors.New(i18n.M(loc, "err.quit.stop_failed", i18n.Vars{"name": vm.Name}))
				}
				if next == nil {
					cp := vm
					next = &cp
				}
			}
		}
		if next == nil {
			return nil
		}
		stopCtx, cancel := context.WithTimeout(ctx, quitVMTimeout)
		err = stop(stopCtx, *next)
		ctxErr := stopCtx.Err()
		cancel()
		if errors.Is(ctxErr, context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
			return errors.New(i18n.M(loc, "err.quit.timeout", i18n.Vars{"name": next.Name}))
		}
		if err != nil {
			return errors.New(i18n.M(loc, "err.quit.stop_failed", i18n.Vars{"name": next.Name}))
		}
		stopped[vmKeyForDriver(next.DriverID, next.Name)] = true
	}
}
