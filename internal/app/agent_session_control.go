package app

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/plugin"
)

// handlePluginPermissionDeniedForVM immediately aborts any active Agent or
// auto-install session owned by pluginID on vmKey when permission is denied,
// wipes temporary credentials, unlocks VM input, notifies the plugin to stop,
// and falls back to showing the original manual installation guide.
func (a *App) handlePluginPermissionDeniedForVM(mgr *plugin.Manager, pluginID, vmKey, vmName, reason string) {
	if mgr == nil {
		a.mu.Lock()
		mgr = a.pluginMgr
		a.mu.Unlock()
	}
	vmKey = strings.TrimSpace(vmKey)
	driverID := ""
	if ref, ok := driver.ParseVMRef(vmKey); ok {
		driverID = ref.DriverID
		if strings.TrimSpace(vmName) == "" {
			vmName = ref.Name
		}
	} else if strings.TrimSpace(vmName) == "" && vmKey != "" {
		vmName = vmKey
	}
	if reason == "" {
		reason = "permission_denied"
	}

	a.sessions.mu.Lock()
	existing := a.sessions.active[vmKey]
	otherActive := existing != nil && pluginID != "" && existing.pluginID != pluginID
	completedEnt, hasCompleted := a.sessions.completedOverlays[vmKey]
	otherCompleted := hasCompleted && pluginID != "" && completedEnt.pluginID != pluginID
	sess := existing
	if otherActive {
		sess = nil
	}
	if sess != nil {
		delete(a.sessions.active, vmKey)
		delete(a.sessions.completedOverlays, vmKey)
	}
	ov := a.sessions.overlay
	a.sessions.mu.Unlock()

	if sess == nil {
		if otherActive || otherCompleted {
			return
		}
		a.restoreManualInstallGuideFallback(driverID, vmName)
		return
	}

	sess.cancel()
	if sess.ephemeralGrant {
		a.revokeEphemeralVMAccess(sess.pluginID, vmKey)
	}
	if mgr != nil && sess.secretSetting != "" {
		_ = mgr.SetSettings(sess.pluginID, vmKey, map[string]any{sess.secretSetting: ""})
	}
	a.revokeApprovedProtectedPhaseForPluginVM(sess.pluginID, vmKey, reason)
	if ov != nil {
		ov.Remove(vmKey)
	}
	a.syncTakeoverTargets()

	fallbackMsg := i18n.T(a.computerUseLocale(), "agent.session.denied_fallback")
	if mgr != nil {
		mgr.NotifySidecar(sess.pluginID, "session/stopped", map[string]any{
			"vm":      vmKey,
			"reason":  reason,
			"message": fallbackMsg,
		})
		if mgr.Broker() != nil {
			mgr.Broker().Audit(sess.pluginID, "SESSION_END", vmKey+" "+reason)
		}
	}
	a.prepareInstallGuideRestoreAfterSession(sess, false)
	a.restoreManualInstallGuideFallback(sess.driverID, sess.vmName)
}

func (a *App) resolveAbortTargetForVMRef(vmRefHint string) (vmKey, vmName string) {
	vmRefHint = strings.TrimSpace(vmRefHint)
	if vmRefHint == "" {
		return "", ""
	}
	if vm, err := a.resolveComputerUseVMInfo(vmRefHint); err == nil {
		return vm.Ref().Key(), vm.Name
	}
	if ref, ok := driver.ParseVMRef(vmRefHint); ok {
		return ref.Key(), ref.Name
	}
	return vmKeyForDriver("", vmRefHint), vmRefHint
}

// abortAgentSessionForVMRef handles a per-VM authorization denial (such as
// allow_ai_access disabled for one VM) without disturbing the plugin's active
// sessions on other authorized VMs.
func (a *App) abortAgentSessionForVMRef(mgr *plugin.Manager, pluginID, vmRefHint, reason string, includeUnownedHint bool) {
	vmKey, vmName := a.resolveAbortTargetForVMRef(vmRefHint)
	if vmKey == "" {
		return
	}
	if includeUnownedHint || a.hasActiveAgentSessionOwnedBy(vmKey, pluginID) {
		a.handlePluginPermissionDeniedForVM(mgr, pluginID, vmKey, vmName, reason)
	}
}

func (a *App) abortAgentSessionsForPluginPermissionDenial(mgr *plugin.Manager, pluginID, vmRefHint, reason string, includeUnownedHint bool) {
	type target struct {
		vmKey  string
		vmName string
	}
	seen := map[string]bool{}
	var targets []target

	if pluginID != "" {
		a.sessions.mu.Lock()
		for k, s := range a.sessions.active {
			if s != nil && s.pluginID == pluginID && !seen[k] {
				seen[k] = true
				targets = append(targets, target{vmKey: k, vmName: s.vmName})
			}
		}
		a.sessions.mu.Unlock()
	}

	if vmKey, vmName := a.resolveAbortTargetForVMRef(vmRefHint); vmKey != "" {
		if !seen[vmKey] && (includeUnownedHint || a.hasActiveAgentSessionOwnedBy(vmKey, pluginID)) {
			seen[vmKey] = true
			targets = append(targets, target{vmKey: vmKey, vmName: vmName})
		}
	}

	for _, t := range targets {
		a.handlePluginPermissionDeniedForVM(mgr, pluginID, t.vmKey, t.vmName, reason)
	}
}

func (a *App) endAgentSession(mgr *plugin.Manager, pluginID, vmKey, reason string) {
	a.sessions.mu.Lock()
	sess := a.sessions.active[vmKey]
	if sess == nil || (pluginID != "" && sess.pluginID != pluginID) {
		a.sessions.mu.Unlock()
		return
	}
	delete(a.sessions.active, vmKey)
	completed := strings.EqualFold(strings.TrimSpace(sess.status), "completed")
	a.sessions.mu.Unlock()

	sess.cancel()
	if sess.ephemeralGrant {
		a.revokeEphemeralVMAccess(sess.pluginID, vmKey)
	}
	if mgr == nil {
		a.mu.Lock()
		mgr = a.pluginMgr
		a.mu.Unlock()
	}
	if mgr != nil && sess.secretSetting != "" && (!completed || !sess.saveUnlockCredential) {
		_ = mgr.SetSettings(sess.pluginID, vmKey, map[string]any{sess.secretSetting: ""})
	}
	if reason == "confirmation_denied" || reason == "permission_denied" {
		a.revokeApprovedProtectedPhaseForPluginVM(sess.pluginID, vmKey, reason)
	} else {
		a.revokeProtectedPhaseForPluginVM(sess.pluginID, vmKey, reason)
	}
	handOffToGuide := a.prepareInstallGuideRestoreAfterSession(sess, completed)

	showCompleted := false
	removeOverlay := false
	a.sessions.mu.Lock()
	if a.sessions.active[vmKey] == nil {
		if completed && !handOffToGuide {
			if a.sessions.completedOverlays == nil {
				a.sessions.completedOverlays = map[string]completedOverlayEntry{}
			}
			a.sessions.completedOverlays[vmKey] = completedOverlayEntry{
				pluginID: sess.pluginID,
				driverID: sess.driverID,
				vmName:   sess.vmName,
				pid:      sess.lastOverlayPID,
			}
			showCompleted = true
		} else {
			delete(a.sessions.completedOverlays, vmKey)
			removeOverlay = true
		}
	}
	ov := a.sessions.overlay
	a.sessions.mu.Unlock()

	if showCompleted {
		a.showCompletedSessionOverlay(sess)
	} else if removeOverlay && ov != nil {
		ov.Remove(vmKey)
	}
	if mgr != nil && mgr.Broker() != nil {
		mgr.Broker().Audit(sess.pluginID, "SESSION_END", vmKey+" "+reason)
	}
	a.syncTakeoverTargets()
	if handOffToGuide || isMacOSDriverID(sess.driverID) {
		a.wakePoll()
	}
	a.emitStateChangedEvent()
}

// stopAgentSessionsForInactivePlugins tears down any live Agent/auto-install
// sessions whose owning plugin is no longer active (for example when the user
// disables the plugin mid-run), removing the VM-window overlay, unlocking input,
// and revoking ephemeral and protected-phase grants.
func (a *App) stopAgentSessionsForInactivePlugins(mgr *plugin.Manager) {
	if mgr == nil || mgr.Registry() == nil {
		return
	}
	reg := mgr.Registry()
	var stale []*agentSession
	type staleCompletedItem struct {
		key string
		ent completedOverlayEntry
	}
	var staleCompleted []staleCompletedItem
	a.sessions.mu.Lock()
	for key, sess := range a.sessions.active {
		if sess != nil && !reg.IsActive(sess.pluginID) {
			stale = append(stale, sess)
			delete(a.sessions.active, key)
		}
	}
	for key, ent := range a.sessions.completedOverlays {
		if !reg.IsActive(ent.pluginID) {
			staleCompleted = append(staleCompleted, staleCompletedItem{key: key, ent: ent})
			delete(a.sessions.completedOverlays, key)
		}
	}
	ov := a.sessions.overlay
	a.sessions.mu.Unlock()
	a.revokeProtectedPhaseForInactivePlugins(reg, mgr.Broker(), "plugin_disabled")
	if len(stale) == 0 && len(staleCompleted) == 0 {
		return
	}
	restoreGuides := false
	for _, item := range staleCompleted {
		if ov != nil {
			ov.Remove(item.key)
		}
		if item.ent.vmName != "" && isMacOSDriverID(item.ent.driverID) {
			a.markInstallGuideRecheck(item.ent.vmName)
			restoreGuides = true
		}
	}
	for _, sess := range stale {
		sess.cancel()
		a.revokeProtectedPhaseForPluginVM(sess.pluginID, sess.vmKey, "plugin_disabled")
		if sess.ephemeralGrant {
			a.revokeEphemeralVMAccess(sess.pluginID, sess.vmKey)
		}
		if sess.secretSetting != "" {
			_ = mgr.SetSettings(sess.pluginID, sess.vmKey, map[string]any{sess.secretSetting: ""})
		}
		if ov != nil {
			ov.Remove(sess.vmKey)
		}
		if mgr.Broker() != nil {
			mgr.Broker().Audit(sess.pluginID, "SESSION_END", sess.vmKey+" plugin_disabled")
		}
		if a.prepareInstallGuideRestoreAfterSession(sess, false) || isMacOSDriverID(sess.driverID) {
			restoreGuides = true
		}
	}
	a.syncTakeoverTargets()
	if restoreGuides {
		a.wakePoll()
	}
	a.emitStateChangedEvent()
}

// StopAgentSession immediately cancels the active Agent/auto-install session on
// the VM, revokes protected-phase authorization, notifies the plugin via
// `session/stopped`, and tears down the VM-window overlay.
func (a *App) StopAgentSession(driverID, name string) error {
	key := vmKeyForDriver(driverID, name)
	a.sessions.mu.Lock()
	sess := a.sessions.active[key]
	if sess != nil {
		delete(a.sessions.active, key)
	}
	completedEnt, hadCompleted := a.sessions.completedOverlays[key]
	delete(a.sessions.completedOverlays, key)
	ov := a.sessions.overlay
	a.sessions.mu.Unlock()

	a.revokeProtectedPhaseForVM(key, "user_stopped")
	if ov != nil {
		ov.Remove(key)
	}
	a.syncTakeoverTargets()

	a.mu.Lock()
	mgr := a.pluginMgr
	a.mu.Unlock()

	restoreGuide := false
	if sess != nil {
		sess.cancel()
		if sess.ephemeralGrant {
			a.revokeEphemeralVMAccess(sess.pluginID, key)
		}
		if mgr != nil {
			if sess.secretSetting != "" {
				_ = mgr.SetSettings(sess.pluginID, key, map[string]any{sess.secretSetting: ""})
			}
			mgr.NotifySidecar(sess.pluginID, "session/stopped", map[string]any{
				"vm":     key,
				"reason": "user_stopped",
			})
			if mgr.Broker() != nil {
				mgr.Broker().Audit(sess.pluginID, "SESSION_STOP", key)
			}
		}
		if a.prepareInstallGuideRestoreAfterSession(sess, false) || isMacOSDriverID(sess.driverID) {
			restoreGuide = true
		}
	} else if hadCompleted && completedEnt.vmName != "" && isMacOSDriverID(completedEnt.driverID) {
		a.markInstallGuideRecheck(completedEnt.vmName)
		restoreGuide = true
	}
	if restoreGuide {
		a.wakePoll()
	}
	a.emitStateChangedEvent()
	return nil
}

// PauseAgentSession pauses an active Agent/auto-install session on the VM,
// immediately unlocks physical mouse/keyboard input on the VM window, and
// notifies the owning Sidecar (`session/paused`).
func (a *App) PauseAgentSession(driverID, name string) error {
	key := vmKeyForDriver(driverID, name)
	loc := a.computerUseLocale()
	a.sessions.mu.Lock()
	sess := a.sessions.active[key]
	if sess == nil {
		a.sessions.mu.Unlock()
		return nil
	}
	sess.pausedForUser = true
	sess.hostPaused = true
	sess.status = "paused_for_user"
	sess.message = i18n.T(loc, "agent.session.paused_by_user")
	pluginID := sess.pluginID
	a.sessions.mu.Unlock()

	a.syncTakeoverTargets()
	a.mu.Lock()
	mgr := a.pluginMgr
	a.mu.Unlock()
	if mgr != nil {
		mgr.NotifySidecar(pluginID, "session/paused", map[string]any{
			"vm":     key,
			"reason": "user_paused",
		})
		if mgr.Broker() != nil {
			mgr.Broker().Audit(pluginID, "SESSION_PAUSE", key)
		}
	}
	a.refreshAgentSessionVisuals(key)
	a.emitStateChangedEvent()
	return nil
}

// ResumeAgentSession clears a takeover or paused_for_user hold on the VM,
// restores any session input lock, and notifies the owning Sidecar (`session/resumed`).
func (a *App) ResumeAgentSession(driverID, name string) error {
	return a.resumeAgentSessionGuarded(nil, driverID, name, nil)
}

// resumeAgentSessionGuarded atomically verifies guard (under sessions.mu ->
// App.mu) before resuming an agent session and notifies the guard-pinned
// plugin manager so a stale control approval can never mutate a new generation.
func (a *App) resumeAgentSessionGuarded(pinnedMgr *plugin.Manager, driverID, name string, guard *controlResumeGuard) error {
	key := vmKeyForDriver(driverID, name)
	a.sessions.mu.Lock()
	if guard != nil {
		a.mu.Lock()
		gerr := a.verifyControlResumeGuardLocked(guard)
		a.mu.Unlock()
		if gerr != nil {
			a.sessions.mu.Unlock()
			return gerr
		}
	}
	sess := a.sessions.active[key]
	if sess == nil {
		a.sessions.mu.Unlock()
		return nil
	}
	sess.takeoverPaused = false
	sess.takeoverUntil = time.Time{}
	sess.pausedForUser = false
	sess.hostPaused = false
	if sess.status == "paused_for_user" {
		sess.status = "running"
		sess.message = ""
	}
	pluginID := sess.pluginID
	a.sessions.mu.Unlock()

	a.syncTakeoverTargets()
	mgr := pinnedMgr
	if mgr == nil && guard == nil {
		a.mu.Lock()
		mgr = a.pluginMgr
		a.mu.Unlock()
	}
	if mgr != nil {
		mgr.NotifySidecar(pluginID, "session/resumed", map[string]any{"vm": key})
		if mgr.Broker() != nil {
			mgr.Broker().Audit(pluginID, "SESSION_RESUME", key)
		}
	}
	a.refreshAgentSessionVisuals(key)
	a.emitStateChangedEvent()
	return nil
}

// grantEphemeralVMAccessGuarded atomically verifies guard (under sessions.mu ->
// App.mu) before recording an ephemeral VM access grant.
func (a *App) grantEphemeralVMAccessGuarded(pluginID, vmKey string, guard *controlResumeGuard) error {
	a.sessions.mu.Lock()
	defer a.sessions.mu.Unlock()
	if guard != nil {
		a.mu.Lock()
		gerr := a.verifyControlResumeGuardLocked(guard)
		a.mu.Unlock()
		if gerr != nil {
			return gerr
		}
	}
	if a.sessions.ephemeralVMAccess == nil {
		a.sessions.ephemeralVMAccess = map[string]map[string]bool{}
	}
	if a.sessions.ephemeralVMAccess[pluginID] == nil {
		a.sessions.ephemeralVMAccess[pluginID] = map[string]bool{}
	}
	a.sessions.ephemeralVMAccess[pluginID][vmKey] = true
	return nil
}

// grantProtectedPhaseGuarded atomically verifies guard (under confirm.mu ->
// App.mu) before recording a protected-phase grant against the pinned manager.
func (a *App) grantProtectedPhaseGuarded(pinnedMgr *plugin.Manager, pluginID, vmKey, phase string, durationMinutes int, untilPhaseExit bool, guard *controlResumeGuard) error {
	if phase == "" {
		phase = driver.PhaseInstaller
	}
	now := time.Now()
	grant := protectedPhaseGrant{
		pluginID:       pluginID,
		vmKey:          vmKey,
		phase:          phase,
		grantedAt:      now,
		untilPhaseExit: untilPhaseExit,
	}
	if !untilPhaseExit {
		grant.expiresAt = now.Add(normalizeGrantDuration(durationMinutes))
	}
	var broker *plugin.Broker
	if pinnedMgr != nil {
		broker = pinnedMgr.Broker()
	}
	a.confirm.mu.Lock()
	if guard != nil {
		a.mu.Lock()
		gerr := a.verifyControlResumeGuardLocked(guard)
		a.mu.Unlock()
		if gerr != nil {
			a.confirm.mu.Unlock()
			return gerr
		}
	} else if broker == nil {
		a.mu.Lock()
		if a.pluginMgr != nil {
			broker = a.pluginMgr.Broker()
		}
		a.mu.Unlock()
	}
	if a.confirm.protectedPhaseGrants == nil {
		a.confirm.protectedPhaseGrants = map[phaseGrantKey]protectedPhaseGrant{}
	}
	a.confirm.protectedPhaseGrants[phaseGrantKey{pluginID: pluginID, vmKey: vmKey}] = grant
	a.confirm.mu.Unlock()
	if broker != nil {
		scope := fmt.Sprintf("%s:%dm", phase, durationMinutes)
		if untilPhaseExit {
			scope = phase + ":until_phase_exit"
		}
		broker.Audit(pluginID, "PHASE_AUTH_GRANTED", vmKey+" "+scope)
	}
	a.refreshAgentSessionVisuals(vmKey)
	return nil
}

func (a *App) handlePhysicalUserTakeover(vmKey, reason string) {
	now := time.Now()
	a.mu.Lock()
	pauseSec := 5
	if a.cfg != nil {
		pauseSec = a.cfg.EffectiveAgentTakeoverPauseSec()
	}
	mgr := a.pluginMgr
	a.mu.Unlock()

	a.sessions.mu.Lock()
	sess := a.sessions.active[vmKey]
	if sess == nil {
		a.sessions.mu.Unlock()
		return
	}
	manual := pauseSec == 0 || sess.takeoverPolicy == "manual"
	wasPaused := sess.takeoverPaused
	sess.takeoverPaused = true
	if manual {
		sess.takeoverUntil = time.Time{}
		sess.pausedForUser = true
		sess.hostPaused = true
	} else {
		sess.takeoverUntil = now.Add(time.Duration(pauseSec) * time.Second)
	}
	pluginID := sess.pluginID
	a.sessions.mu.Unlock()

	if mgr != nil {
		mgr.NotifySidecar(pluginID, "console/userTakeover", map[string]any{
			"vm":            vmKey,
			"reason":        reason,
			"manual_resume": manual,
			"pause_seconds": pauseSec,
		})
		if !wasPaused && mgr.Broker() != nil {
			mgr.Broker().Audit(pluginID, "SESSION_TAKEOVER", vmKey+" "+reason)
		}
	}
	a.refreshAgentSessionVisuals(vmKey)
	a.emitStateChangedEvent()
}

func (a *App) checkUserTakeover(vmKey, vmName string) error {
	now := time.Now()
	a.sessions.mu.Lock()
	sess := a.sessions.active[vmKey]
	if sess == nil {
		a.sessions.mu.Unlock()
		return nil
	}
	if sess.takeoverPaused {
		if !sess.takeoverUntil.IsZero() && !now.Before(sess.takeoverUntil) {
			sess.takeoverPaused = false
			sess.takeoverUntil = time.Time{}
			a.sessions.mu.Unlock()
			a.refreshAgentSessionVisuals(vmKey)
			return nil
		}
		a.sessions.mu.Unlock()
		return a.computerUseHostError("user_takeover", "err.computer_use.user_takeover", i18n.Vars{"name": vmName})
	}
	if sess.pausedForUser {
		a.sessions.mu.Unlock()
		return a.computerUseHostError("session_paused", "err.computer_use.session_paused", i18n.Vars{"name": vmName})
	}
	a.sessions.mu.Unlock()
	return nil
}

// activeAgentSessions returns live snapshots of all active remote-control sessions.
func (a *App) activeAgentSessions() []AgentSessionView {
	now := time.Now()
	loc := a.computerUseLocale()
	a.sessions.mu.Lock()
	views := make([]AgentSessionView, 0, len(a.sessions.active))
	for _, s := range a.sessions.active {
		if s.takeoverPaused && !s.takeoverUntil.IsZero() && !now.Before(s.takeoverUntil) {
			s.takeoverPaused = false
			s.takeoverUntil = time.Time{}
		}
		running := s.status == "" || s.status == "running"
		inputLocked := s.takeoverPolicy == "lock" && running && !s.pausedForUser && !s.takeoverPaused
		v := AgentSessionView{
			VMKey:              s.vmKey,
			DriverID:           s.driverID,
			VMName:             s.vmName,
			PluginID:           s.pluginID,
			PluginName:         s.pluginName,
			Label:              s.label,
			Stage:              s.stage,
			StageLabel:         stageKnownName(loc, s.stage),
			Status:             s.status,
			Message:            s.message,
			TakeoverPolicy:     s.takeoverPolicy,
			InputLocked:        inputLocked,
			PausedForUser:      s.pausedForUser,
			TakeoverPaused:     s.takeoverPaused,
			TakeoverManualWait: s.takeoverPaused && s.takeoverUntil.IsZero(),
			StartedAt:          s.startedAt.UTC().Format(time.RFC3339),
		}
		if s.takeoverPaused && !s.takeoverUntil.IsZero() {
			rem := int(s.takeoverUntil.Sub(now).Seconds()) + 1
			if rem < 0 {
				rem = 0
			}
			v.TakeoverRemainSec = rem
		}
		views = append(views, v)
	}
	a.sessions.mu.Unlock()

	for i := range views {
		if grant, ok := a.lookupProtectedPhaseGrant(views[i].PluginID, views[i].VMKey); ok && grant.isActive(now) {
			views[i].Phase = grant.phase
			views[i].AuthUntilPhaseExit = grant.untilPhaseExit
			views[i].AuthRemainingSec = grant.remainingSeconds(now)
		}
	}
	sort.Slice(views, func(i, j int) bool { return views[i].VMKey < views[j].VMKey })
	return views
}

func (a *App) syncTakeoverTargets() {
	a.mu.Lock()
	hasWindow := a.ctx != nil
	a.mu.Unlock()
	if !hasWindow {
		return
	}
	sessions := a.activeAgentSessions()
	targets := make(map[uint32]host.TakeoverTarget, len(sessions))
	for _, s := range sessions {
		var pid uint32
		if polled, ok := a.polledVMForDriver(s.DriverID, s.VMName); ok && polled.State == "running" && polled.PID != nil && *polled.PID > 0 {
			pid = uint32(*polled.PID)
		} else {
			a.sessions.mu.Lock()
			if live := a.sessions.active[s.VMKey]; live != nil {
				pid = live.lastOverlayPID
			}
			a.sessions.mu.Unlock()
		}
		if pid == 0 {
			continue
		}
		if s.TakeoverPolicy == "lock" {
			// Locked sessions only intercept input while actively running; pausing
			// removes the PID immediately so the user can interact freely.
			if s.InputLocked {
				targets[pid] = host.TakeoverTarget{VMKey: s.VMKey, LockInput: true}
			}
			continue
		}
		targets[pid] = host.TakeoverTarget{VMKey: s.VMKey, LockInput: false}
	}
	a.sessions.mu.Lock()
	if a.sessions.shuttingDown {
		a.sessions.mu.Unlock()
		return
	}
	if a.sessions.takeoverMon == nil && len(targets) > 0 {
		mon := host.NewTakeoverMonitor(a.handlePhysicalUserTakeover)
		mon.SetOnHookError(func(err error) {
			a.emitLog("", "[agent] takeover hook error: "+err.Error())
		})
		a.sessions.takeoverMon = mon
	}
	mon := a.sessions.takeoverMon
	a.sessions.mu.Unlock()
	if mon != nil {
		mon.SetTargetRules(targets)
	}
}

func (a *App) closeAgentSessions() {
	a.sessions.mu.Lock()
	a.sessions.shuttingDown = true
	mon := a.sessions.takeoverMon
	a.sessions.takeoverMon = nil
	ov := a.sessions.overlay
	a.sessions.overlay = nil
	sessions := a.sessions.active
	a.sessions.active = nil
	a.sessions.completedOverlays = nil
	a.sessions.ephemeralVMAccess = nil
	a.sessions.mu.Unlock()
	for _, s := range sessions {
		s.cancel()
	}
	if mon != nil {
		mon.Close()
	}
	if ov != nil {
		ov.Close()
	}
}
