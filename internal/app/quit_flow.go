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
	vmsvc "github.com/Nwflower/reims-go/internal/service/vm"
)

const quitVMTimeout = vmsvc.QuitVMTimeout

// beginVMMutation shares admission with starts, including automation callers.
func (a *App) beginVMMutation() (*vmlifecycle.Service, func(), error) {
	release, err := a.beginVMStart()
	if err != nil {
		return nil, nil, err
	}
	svc, err := a.requireLifecycleService()
	if err != nil {
		release()
		return nil, nil, err
	}
	return svc, release, nil
}

func (a *App) beginVMStart() (func(), error) {
	return a.beginVMStartGuarded(nil)
}

func (a *App) beginVMStartGuarded(guard *controlResumeGuard) (func(), error) {
	_, release, err := admitMutation(a, guard, false)
	return release, err
}

func (a *App) beginVMCreate() (context.Context, func(), error) {
	return admitMutation(a, nil, true)
}

// Count the reservation before doing I/O so quit and migration see it.
// Revalidate and publish the create context in one critical section.
func admitMutation(a *App, guard *controlResumeGuard, create bool) (context.Context, func(), error) {
	check := func() error {
		if err := a.verifyControlResumeGuardLocked(guard); err != nil {
			return err
		}
		if a.shell.quitMode != "" || a.shell.allowQuit || a.shell.shuttingDown {
			return errors.New(i18n.T(a.cfg.Locale, "quitInProgress"))
		}
		return a.requireWritableDataRootLocked()
	}
	a.mu.Lock()
	if err := check(); err != nil {
		a.mu.Unlock()
		return nil, nil, err
	}
	root, gen, loc, admit := a.cfg.DataRoot, a.shell.dataRootGen, a.cfg.Locale, a.shell.core.AcquireVMMutation
	if a.vm.mutations == 0 {
		a.vm.drained = make(chan struct{})
	}
	a.vm.mutations++
	a.mu.Unlock()
	unlock, err := vmsvc.AcquireMutation(root, loc, admit)
	release := func() {
		if unlock != nil {
			unlock()
		}
		a.mu.Lock()
		a.vm.mutations--
		if a.vm.mutations == 0 {
			close(a.vm.drained)
			a.vm.drained = nil
		}
		a.mu.Unlock()
	}
	a.mu.Lock()
	if err == nil {
		if root != a.cfg.DataRoot || gen != a.shell.dataRootGen {
			err = config.ErrVMAdmissionFrozen
		} else {
			err = check()
		}
	}
	if err != nil {
		a.mu.Unlock()
		release()
		return nil, nil, err
	}
	if create && a.vm.createCtx == nil {
		a.vm.createCtx, a.vm.cancelCreates = context.WithCancel(a.baseCtxLocked())
	}
	ctx := a.vm.createCtx
	a.mu.Unlock()
	return ctx, release, nil
}

// QuitApp exits the desktop app and leaves its guests running.
func (a *App) QuitApp() {
	_ = a.quitApp("", nil)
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
	a.vm.cancelPendingCreates()
	a.commitQuitLocked()
}

func (v *vmInventoryController) cancelPendingCreates() {
	if v.cancelCreates != nil {
		v.cancelCreates()
		v.createCtx, v.cancelCreates = nil, nil
	}
}

// commitQuitLocked releases App.mu before notifying the process owner.
func (a *App) commitQuitLocked() error {
	ui := a.ui.Current()
	handoff := a.shell.quitMode == nativeHandoff
	a.shell.allowQuit = true
	a.mu.Unlock()
	if quit := a.shell.core.Quit; quit != nil {
		quit()
		return nil
	}
	err := ui.Quit()
	if err != nil && handoff {
		a.mu.Lock()
		a.shell.allowQuit = false
		a.mu.Unlock()
	}
	return err
}

// ForceQuitApp powers off all running guests before exiting.
func (a *App) ForceQuitApp() error {
	return a.quitApp("force", a.forceStopRunningVMs)
}

const nativeHandoff = "native-handoff"

// StartVMNativeMode transfers a stopped VM to the standalone supervisor.
func (a *App) StartVMNativeMode(driverID, name string) error {
	ref := driver.NewVMRef(driverID, name)
	if err := vmsvc.CheckNativeTarget(ref); err != nil {
		return err
	}
	return a.quitApp(nativeHandoff, func(ctx context.Context) error {
		svc, err := a.requireLifecycleService()
		if err != nil {
			return err
		}
		a.mu.Lock()
		cfg, resolve, lifetime := *a.cfg, a.shell.nativeRuntime, a.pluginGeneration.context()
		a.mu.Unlock()
		release, err := config.LockForUse(cfg.Locale)
		if err != nil {
			return err
		}
		defer release()
		return vmsvc.NewNativeHandoffService(nil, svc).HandoffVM(ctx, &cfg, ref, resolve, func() error {
			a.mu.Lock()
			if ctx.Err() != nil || lifetime.Err() != nil || a.shell.shuttingDown || a.shell.reloadDone != nil || a.lifecycleSvc != svc {
				a.mu.Unlock()
				return errors.New("native handoff canceled or driver lifecycle changed")
			}
			return a.commitQuitLocked()
		})
	})
}

func (a *App) quitApp(mode string, prepare func(context.Context) error) error {
	a.mu.Lock()
	if a.shell.migratingData || mode == nativeHandoff {
		if err := a.requireWritableDataRootLocked(); err != nil {
			a.mu.Unlock()
			return err
		}
	}
	if a.shell.allowQuit || a.shell.quitMode != "" {
		var err error
		if mode == nativeHandoff {
			err = errors.New(i18n.T(a.cfg.Locale, "quitInProgress"))
		}
		a.mu.Unlock()
		return err
	}
	a.vm.cancelPendingCreates()
	if prepare == nil {
		a.commitQuitLocked()
		return nil
	}
	a.shell.quitMode = mode
	if mode == "force" {
		a.vm.shutdowns.InterruptAll()
	}
	drained, ctx := a.vm.drained, a.baseCtxLocked()
	if mode == nativeHandoff {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		stop := context.AfterFunc(a.pluginGeneration.context(), cancel)
		defer stop()
	}
	a.mu.Unlock()
	a.emitStateChanged()
	if drained != nil {
		select {
		case <-drained:
		case <-ctx.Done():
		}
	}
	err := ctx.Err()
	if err == nil {
		err = prepare(ctx)
	}
	a.mu.Lock()
	if mode == nativeHandoff && err == nil {
		// Only the authenticated ACK callback may commit this exit.
		if a.shell.allowQuit {
			a.mu.Unlock()
			return nil
		}
		err = errors.New("native handoff ended without a confirmed exit")
	}
	if err != nil {
		if !errors.Is(err, vmsvc.ErrAgentTerminationUnconfirmed) {
			a.shell.quitMode = ""
		}
		a.mu.Unlock()
		a.emitStateChanged()
		return err
	}
	a.commitQuitLocked()
	return nil
}

// Force quit may use an already published service even in read-only mode.
// Wait only while a replacement is pending, bounded by the caller's deadline.
func (a *App) lifecycleServiceForForceQuit(ctx context.Context) (*vmlifecycle.Service, error) {
	for {
		a.mu.Lock()
		svc, done, shuttingDown := a.lifecycleSvc, a.shell.reloadDone, a.shell.shuttingDown
		a.mu.Unlock()
		if svc != nil {
			return svc, nil
		}
		if done == nil || shuttingDown {
			return a.requireLifecycleService()
		}
		select {
		case <-done:
		case <-ctx.Done():
			return nil, &ServiceUnavailableError{Service: "driver lifecycle", Reason: "reloading"}
		}
	}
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
		return vmsvc.ListItems(ctx, svc)
	}
	return vmsvc.StopListedVMs(ctx, loc, list, func(ctx context.Context, vm driver.VMListItem) error {
		svc, err := a.lifecycleServiceForForceQuit(ctx)
		if err != nil {
			return err
		}
		return a.stopVMWithService(ctx, svc, vm.DriverID, vm.Name, true)
	})
}
