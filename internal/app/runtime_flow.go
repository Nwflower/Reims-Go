package app

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	runtimesvc "github.com/Nwflower/reims-go/internal/service/runtime"
)

func fyRunMacOSHost() bool { return rt.HostRuntimePlatform() == "windows-x86_64" }

func macOSDriverRuntime(cfg *config.Config, d driver.Driver) (*rt.Installed, error) {
	if d != nil && d.RuntimeKind() != rt.FyRunKind {
		return rt.ResolveActive(cfg)
	}
	return macOSRuntime(cfg)
}

func macOSRuntime(cfg *config.Config) (*rt.Installed, error) {
	if !fyRunMacOSHost() {
		return rt.ResolveActive(cfg)
	}
	active, err := rt.ResolveForKind(cfg, rt.FyRunKind)
	if err != nil {
		return nil, i18n.NewCodedError(i18n.EffectiveLocale(cfg.Locale), "E_FYRUN_RUNTIME_MISSING", "runtime.fyrun_macos_missing", nil, fmt.Errorf("FyRun %s: %w", rt.FyRunMacOSCapability, err))
	}
	if err := active.CheckFyRunMacOS(); err != nil {
		if errors.Is(err, rt.ErrFyRunX86Graphics) {
			return nil, i18n.NewCodedError(i18n.EffectiveLocale(cfg.Locale), "E_FYRUN_X86_GRAPHICS", "runtime.fyrun_x86_graphics", nil, err)
		}
		return nil, i18n.NewCodedError(i18n.EffectiveLocale(cfg.Locale), "E_FYRUN_RUNTIME_MISSING", "runtime.fyrun_macos_missing", nil, err)
	}
	return active, nil
}

func (a *App) InstallRuntimeArchive(archivePath string) (*rt.Installed, error) {
	a.mu.Lock()
	cfg := *a.cfg
	loc := i18n.EffectiveLocale(cfg.Locale)
	a.mu.Unlock()
	if err := a.requireWritableDataRoot(); err != nil {
		return nil, err
	}
	a.emitLog("runtime", "Installing portable runtime: "+archivePath)
	inst, active, err := a.updates.remote.InstallArchive(a.baseCtx(), &cfg, loc, archivePath, func(_ context.Context, cfg *config.Config, commit string) (string, error) {
		return a.activateInstalledRuntime(cfg, commit)
	})
	if inst != nil {
		a.emitStateChangedScope("runtime")
	}
	if err != nil {
		if inst == nil {
			a.emitLog("runtime", "Install failed: "+err.Error())
		} else {
			a.emitLog("runtime", err.Error())
		}
		return inst, err
	}
	if inst.Kind == rt.StambhaKind {
		a.emitLog("runtime", fmt.Sprintf("Runtime %s installed -> %s", inst.Commit, inst.Dir))
		return inst, nil
	}
	a.emitLog("runtime", fmt.Sprintf("Installed runtime %s (%s), active runtime %s", inst.Commit, inst.Dir, active))
	return inst, nil
}

func (a *App) UseRuntime(commit string) error {
	_, err := a.activateRuntime("", commit)
	return runtimeChanged(a, err)
}

func runtimeChanged(a *App, err error) error {
	if err == nil {
		a.emitStateChangedScope("runtime")
	}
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
		if strings.HasPrefix(commit, rt.FyRunKind+"/") {
			active = commit
		}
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
	return runtimeChanged(a, a.updateSelection(func(cfg *config.Config) error {
		return rt.SetQEMUASLR(a.baseCtx(), cfg, enabled)
	}))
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

	inst, err := runtimesvc.Remove(&cfg, loc, commit)
	if err != nil {
		return err
	}
	if inst.Kind == rt.DefaultKind && cfg.ActiveRuntime == "" {
		a.mu.Lock()
		if sel := strings.TrimPrefix(a.cfg.ActiveRuntime, rt.DefaultKind+"/"); a.cfg.DataRoot == cfg.DataRoot && (sel == inst.Commit || sel == inst.Commit+"-wire2") {
			a.cfg.ActiveRuntime = ""
		}
		a.mu.Unlock()
	}
	a.emitLog("runtime", fmt.Sprintf("Removed runtime %s (%s)", inst.Commit, inst.Dir))
	a.emitStateChangedScope("runtime")
	return nil
}
