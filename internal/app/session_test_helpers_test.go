package app

import (
	"context"
	"strings"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/plugin"
)

func (a *App) grantEphemeralVMAccess(pluginID, vmKey string) {
	_, _ = a.grantEphemeralVMAccessGuarded(pluginID, vmKey, nil)
}

func (a *App) grantProtectedPhase(pluginID, vmKey, phase string, durationMinutes int, untilPhaseExit bool) {
	var broker *plugin.Broker
	a.mu.Lock()
	if a.pluginMgr != nil {
		broker = a.pluginMgr.Broker()
	}
	a.mu.Unlock()
	if phase == "" {
		phase = driver.PhaseInstaller
	}
	a.recordProtectedPhaseGrantGuarded(broker, pluginID, vmKey, phase, durationMinutes, untilPhaseExit, nil)
}

func (a *App) setAgentSessionAutoInstallConfig(vmKey, pluginID, mode, secretSetting string, saveUnlockCredential bool) {
	mode = strings.ToLower(strings.TrimSpace(mode))
	secretSetting = strings.TrimSpace(secretSetting)
	a.sessions.mu.Lock()
	if sess := a.sessions.active[vmKey]; sess != nil && (pluginID == "" || sess.pluginID == pluginID) {
		sess.isAutoInstall = true
		if mode != "" {
			sess.autoInstallMode = mode
		}
		sess.secretSetting = secretSetting
		sess.saveUnlockCredential = saveUnlockCredential
	}
	a.sessions.mu.Unlock()
}

func (a *App) startAutoInstallSessionWatch(vmKey, pluginID string) (context.Context, uint64, bool) {
	return a.startAutoInstallSessionWatchGuarded(vmKey, pluginID, nil)
}
