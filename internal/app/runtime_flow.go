package app

import (
	"errors"
	"fmt"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/i18n"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

func (a *App) InstallRuntimeArchive(archivePath string) (*rt.Installed, error) {
	a.mu.Lock()
	cfg := *a.cfg
	loc := i18n.EffectiveLocale(cfg.Locale)
	a.mu.Unlock()
	if err := a.requireWritableDataRoot(); err != nil {
		return nil, err
	}
	a.emitLog("runtime", "Installing portable runtime: "+archivePath)
	inst, err := rt.InstallFromArchive(&cfg, archivePath, a.runtimeRequirements)
	if err != nil {
		a.emitLog("runtime", "Install failed: "+err.Error())
		if errors.Is(err, rt.ErrRuntimeInUse) {
			return nil, i18n.NewCodedError(loc, "E_RUNTIME_IN_USE", "runtime.install_in_use", nil, err)
		}
		return nil, err
	}
	if inst.Kind == rt.StambhaKind {
		a.emitLog("runtime", fmt.Sprintf("Runtime %s installed -> %s", inst.Commit, inst.Dir))
		return inst, nil
	}
	active, err := a.activateInstalledRuntime(&cfg, inst.Commit)
	if err != nil {
		inst.Active = false
		a.emitLog("runtime", err.Error())
		return inst, err
	}
	inst.Active = active == inst.Commit
	a.emitLog("runtime", fmt.Sprintf("Installed runtime %s (%s), active runtime %s", inst.Commit, inst.Dir, active))
	return inst, nil
}

func (a *App) UseRuntime(commit string) error {
	_, err := a.activateRuntime("", commit)
	return err
}

func (a *App) activateInstalledRuntime(cfg *config.Config, commit string) (string, error) {
	active, err := a.activateRuntime(cfg.DataRoot, commit)
	if err != nil {
		return "", i18n.NewCodedError(i18n.EffectiveLocale(cfg.Locale), "E_RUNTIME_ACTIVATION",
			"runtime.installed_not_activated", i18n.Vars{"commit": commit}, err)
	}
	return active, nil
}

func (a *App) activateRuntime(dataRoot, commit string) (string, error) {
	var active string
	err := a.updateSelection(func(cfg *config.Config) error {
		if dataRoot != "" && cfg.DataRoot != dataRoot {
			return errors.New("data folder changed during runtime install")
		}
		if err := rt.Activate(a.baseCtx(), cfg, commit, a.warnRuntime); err != nil {
			return err
		}
		active = cfg.ActiveRuntime
		return nil
	})
	return active, err
}

func (a *App) warnRuntime(warning error) {
	message := warning.Error()
	a.emitLog("runtime", message)
	a.emit("reims:runtime-warning", message)
}

func (a *App) SetQEMUASLR(enabled bool) error {
	return a.updateSelection(func(cfg *config.Config) error {
		return rt.SetQEMUASLR(a.baseCtx(), cfg, enabled)
	})
}

func (a *App) RemoveRuntime(commit string) error {
	a.mu.Lock()
	if err := a.requireWritableDataRootLocked(); err != nil {
		a.mu.Unlock()
		return err
	}
	cfg := *a.cfg
	loc := i18n.EffectiveLocale(cfg.Locale)
	a.mu.Unlock()

	inst, err := rt.Remove(&cfg, commit)
	if err != nil {
		switch {
		case errors.Is(err, rt.ErrNotFound):
			return errors.New(i18n.T(loc, "runtime.not_found", commit))
		case errors.Is(err, rt.ErrRemoveActive):
			return errors.New(i18n.T(loc, "runtime.remove_active", commit))
		case errors.Is(err, rt.ErrBundledRuntime):
			return errors.New(i18n.T(loc, "runtime.remove_bundled"))
		case errors.Is(err, rt.ErrRuntimeInUse):
			return errors.New(i18n.T(loc, "runtime.remove_in_use", commit))
		default:
			return err
		}
	}
	a.emitLog("runtime", fmt.Sprintf("Removed runtime %s (%s)", inst.Commit, inst.Dir))
	a.emitStateChanged()
	return nil
}
