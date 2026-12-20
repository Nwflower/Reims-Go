package app

import (
	"context"
	"errors"

	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
)

// confirmKindHostMirror marks a host-owned confirmation dialog that offers a
// GitHub mirror, so the desktop dialog omits the requesting-plugin line.
const confirmKindHostMirror = "host_github_mirror"

// openCoreAssetsService returns the service the built-in OpenCore assets plugin
// provides. A disabled plugin yields false, which leaves the create flow with no
// pre-fetch, mirror retry, or OpenCore UI at all.
func (a *App) openCoreAssetsService() (builtin.OpenCoreAssetsService, bool) {
	a.mu.Lock()
	mgr := a.pluginMgr
	a.mu.Unlock()
	if mgr == nil {
		return nil, false
	}
	raw, ok := mgr.Registry().LookupService(builtin.ServiceOpenCoreAssets)
	if !ok {
		return nil, false
	}
	svc, ok := raw.(builtin.OpenCoreAssetsService)
	return svc, ok
}

// ImportOpenCoreResource hands a user-picked OpenCore package to the plugin,
// which stores it under the pinned package it matches and reports its name.
func (a *App) ImportOpenCoreResource(path string) (string, error) {
	if err := a.requireWritableDataRoot(); err != nil {
		return "", err
	}
	svc, ok := a.openCoreAssetsService()
	if !ok {
		return "", errors.New("the OpenCore assets plugin is disabled")
	}
	name, err := svc.Import(a.runtimeConfig(), path)
	if err != nil {
		a.emitLog("host", "OpenCore package import failed: "+err.Error())
		return "", err
	}
	a.emitLog("host", "Imported OpenCore package "+name)
	return name, nil
}

// MissingOpenCoreAssets names the pinned packages that are not cached yet, so
// the settings page can show what still has to be imported or downloaded.
func (a *App) MissingOpenCoreAssets() []string {
	svc, ok := a.openCoreAssetsService()
	if !ok {
		return nil
	}
	return svc.Missing(a.runtimeConfig())
}

// OpenCoreAssetsEnabled reports whether the built-in OpenCore assets plugin is
// active, so the settings page shows its import entry only while it is.
func (a *App) OpenCoreAssetsEnabled() bool {
	_, ok := a.openCoreAssetsService()
	return ok
}

// allowOcMirrorFallback reports whether the user approved retrying failed
// GitHub downloads through the listed mirrors. Changing where a request goes
// needs an explicit choice, so an unconfigured user gets one confirmation
// prompt naming every mirror that would be tried.
func (a *App) allowOcMirrorFallback(ctx context.Context, mirrorEnabled bool, hosts string) bool {
	if mirrorEnabled {
		return true
	}
	loc := a.locale()
	res, err := a.requestHostConfirm(ctx, nil, nil, "", ConfirmPrompt{
		Kind:         confirmKindHostMirror,
		Title:        i18n.T(loc, "confirm.githubMirror.title"),
		Message:      i18n.M(loc, "confirm.githubMirror.message", i18n.Vars{"hosts": hosts}),
		ConfirmLabel: i18n.T(loc, "confirm.githubMirror.allow"),
		CancelLabel:  i18n.T(loc, "confirm.phase.deny"),
		Danger:       true,
	})
	if err != nil {
		return false
	}
	return res.Approved
}
