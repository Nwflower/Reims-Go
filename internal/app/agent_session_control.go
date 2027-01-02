package app

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/plugin"
	vmsvc "github.com/Nwflower/reims-go/internal/service/vm"
	"github.com/Nwflower/reims-go/internal/service/vmuse/agent"
)

// handlePluginPermissionDeniedForVM immediately aborts any active Agent or
// auto-install session owned by pluginID on vmKey when permission is denied,
// wipes temporary credentials, unlocks VM input, notifies the plugin to stop,
// and falls back to showing the original manual installation guide.
func (a *App) handlePluginPermissionDeniedForVM(mgr *plugin.Manager, pluginID, vmKey, vmName, reason string) {
	a.handlePluginPermissionDeniedForVMGuarded(mgr, pluginID, vmKey, vmName, reason, nil, 0)
}

func (a *App) handlePluginPermissionDeniedForVMGuarded(mgr *plugin.Manager, pluginID, vmKey, vmName, reason string, guard *controlResumeGuard, tok uint64, request ...context.Context) {
	if mgr == nil && guard == nil {
		mgr = a.currentPlugins().pluginMgr
	}
	vmKey, driverID, vmName, reason := normalizeDeniedVMTarget(vmKey, vmName, reason)

	var sess *agentSession
	var otherActive, otherCompleted bool
	var ov interface{ Remove(string) }
	a.sessions.mu.Lock()
	a.confirm.mu.Lock()
	if !a.confirm.acceptsReplyLocked(phaseGrantKey{pluginID: pluginID, vmKey: vmKey}, tok) {
		a.confirm.mu.Unlock()
		a.sessions.mu.Unlock()
		return
	}
	gerr := a.withControlGuardLocked(guard, func() {
		sess, otherActive, otherCompleted, ov = a.detachDeniedSessionLocked(pluginID, vmKey)
	})
	a.confirm.mu.Unlock()
	a.sessions.mu.Unlock()
	if gerr != nil {
		return
	}

	a.finalizePermissionDeniedSession(mgr, sess, ov, vmKey, driverID, vmName, reason, otherActive, otherCompleted, true, guard, request...)
}

func normalizeDeniedVMTarget(vmKey, vmName, reason string) (string, string, string, string) {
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
	return vmKey, driverID, vmName, reason
}

// detachDeniedSessionLocked removes any active session owned by pluginID on
// vmKey and revokes its ephemeral access token in the same sessions.mu section.
// Caller must hold a.sessions.mu.
func (a *App) detachDeniedSessionLocked(pluginID, vmKey string) (sess *agentSession, otherActive, otherCompleted bool, ov interface{ Remove(string) }) {
	existing := a.sessions.active[vmKey]
	otherActive = existing != nil && pluginID != "" && existing.pluginID != pluginID
	completedEnt, hasCompleted := a.sessions.completedOverlays[vmKey]
	otherCompleted = hasCompleted && pluginID != "" && completedEnt.pluginID != pluginID
	sess = existing
	if otherActive {
		sess = nil
	}
	if sess != nil {
		delete(a.sessions.active, vmKey)
		delete(a.sessions.completedOverlays, vmKey)
		if sess.ephemeralGrant {
			a.deleteEphemeralVMAccessTokenLocked(sess.pluginID, vmKey, sess.ephemeralToken)
		}
	}
	if a.sessions.overlay != nil {
		ov = a.sessions.overlay
	}
	return sess, otherActive, otherCompleted, ov
}

func (a *App) finalizePermissionDeniedSession(
	mgr *plugin.Manager,
	sess *agentSession,
	ov interface{ Remove(string) },
	vmKey, driverID, vmName, reason string,
	otherActive, otherCompleted bool,
	revokeApprovedPhase bool,
	guard *controlResumeGuard,
	request ...context.Context,
) {
	if sess == nil {
		if otherActive || otherCompleted {
			return
		}
		if a.verifyControlResumeGuard(guard) == nil {
			a.restoreManualInstallGuideFallback(driverID, vmName)
		}
		return
	}

	sess.cancel()
	if mgr != nil && sess.secretSetting != "" && a.verifyControlResumeGuard(guard) == nil && !a.hasActiveAgentSession(vmKey) {
		_ = mgr.SetSecretSetting(sess.pluginID, vmKey, sess.secretSetting, "")
	}
	if revokeApprovedPhase {
		if sess.phaseToken != 0 {
			a.revokeProtectedPhase(phaseRevocation{mgr: mgr, pluginID: sess.pluginID, vmKey: vmKey, token: sess.phaseToken, guard: guard}, reason)
		} else if a.verifyControlResumeGuard(guard) == nil && !a.hasActiveAgentSessionOwnedBy(vmKey, sess.pluginID) {
			a.revokeProtectedPhase(phaseRevocation{mgr: mgr, vmKey: vmKey, pluginID: sess.pluginID, approvedOnly: true, guard: guard}, reason)
		}
	}
	if ov != nil && !a.hasActiveAgentSession(vmKey) {
		ov.Remove(vmKey)
	}
	// Denials without a request deadline can remove a target from existing bindings.
	syncTargets(a, sessionRequest(request...), len(request) > 0)

	fallbackMsg := i18n.T(a.computerUseLocale(), "agent.session.denied_fallback")
	if mgr != nil && a.verifyControlResumeGuard(guard) == nil {
		notifySession(a, mgr, guard, sess, "session/stopped", map[string]any{"reason": reason, "message": fallbackMsg})
		if mgr.Broker() != nil {
			mgr.Broker().Audit(sess.pluginID, "SESSION_END", vmKey+" "+reason)
		}
	}
	a.prepareInstallGuideRestoreAfterSession(sess, false)
	if a.verifyControlResumeGuard(guard) == nil {
		a.restoreManualInstallGuideFallback(sess.driverID, sess.vmName)
	}
}

func (a *App) resolveAbortTargetForVMRef(ctx context.Context, vmRefHint string) (vmKey, vmName string) {
	vmRefHint = strings.TrimSpace(vmRefHint)
	if vmRefHint == "" {
		return "", ""
	}
	if vm, err := a.resolveComputerUseVMInfoContext(ctx, vmRefHint); err == nil {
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
func (a *App) abortAgentSessionForVMRef(mgr *plugin.Manager, pluginID, vmRefHint, reason string, includeUnownedHint bool, guard *controlResumeGuard) {
	vmKey, vmName := a.resolveAbortTargetForVMRef(context.Background(), vmRefHint)
	if vmKey == "" {
		return
	}
	if includeUnownedHint || a.hasActiveAgentSessionOwnedBy(vmKey, pluginID) {
		a.handlePluginPermissionDeniedForVMGuarded(mgr, pluginID, vmKey, vmName, reason, guard, 0)
	}
}

func (a *App) abortAgentSessionsForPluginPermissionDenial(ctx context.Context, mgr *plugin.Manager, pluginID, vmRefHint, reason string, includeUnownedHint bool, guard *controlResumeGuard) {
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

	if vmKey, vmName := a.resolveAbortTargetForVMRef(ctx, vmRefHint); vmKey != "" {
		if !seen[vmKey] && (includeUnownedHint || a.hasActiveAgentSessionOwnedBy(vmKey, pluginID)) {
			seen[vmKey] = true
			targets = append(targets, target{vmKey: vmKey, vmName: vmName})
		}
	}

	for _, t := range targets {
		a.handlePluginPermissionDeniedForVMGuarded(mgr, pluginID, t.vmKey, t.vmName, reason, guard, 0, ctx)
	}
}

func (a *App) finalizeEndedAgentSession(mgr *plugin.Manager, sess *agentSession, vmKey, reason string, completed bool) {
	sess.cancel()
	if mgr == nil {
		mgr = a.currentPlugins().pluginMgr
	}
	if mgr != nil && sess.secretSetting != "" && (!completed || !sess.saveUnlockCredential) && !a.hasActiveAgentSession(vmKey) {
		_ = mgr.SetSecretSetting(sess.pluginID, vmKey, sess.secretSetting, "")
	}
	if sess.phaseToken != 0 {
		a.revokeProtectedPhase(phaseRevocation{mgr: mgr, pluginID: sess.pluginID, vmKey: vmKey, token: sess.phaseToken, guard: nil}, reason)
	} else if !a.hasActiveAgentSessionOwnedBy(vmKey, sess.pluginID) {
		a.revokeProtectedPhase(phaseRevocation{mgr: mgr, vmKey: vmKey, pluginID: sess.pluginID,
			approvedOnly: reason == "confirmation_denied" || reason == "permission_denied"}, reason)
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
				pluginID:    sess.pluginID,
				driverID:    sess.driverID,
				vmName:      sess.vmName,
				pid:         sess.lastOverlayPID,
				completedAt: time.Now(),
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
	a.emitStateChangedScope("session")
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
	a.revokeProtectedPhase(phaseRevocation{mgr: mgr, inactiveIn: reg}, "plugin_disabled")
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
		if sess.ephemeralGrant {
			a.revokeEphemeralVMAccessGuarded(sess.pluginID, sess.vmKey, sess.ephemeralToken, nil)
		}
		if sess.secretSetting != "" {
			_ = mgr.SetSecretSetting(sess.pluginID, sess.vmKey, sess.secretSetting, "")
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
	a.emitStateChangedScope("session")
}

// StopAgentSession immediately cancels the active Agent/auto-install session on
// the VM, revokes protected-phase authorization, notifies the plugin via
// `session/stopped`, and tears down the VM-window overlay.
func (a *App) StopAgentSession(driverID, name string) error {
	return a.stopAgentSessionGuarded(nil, driverID, name, nil, 0)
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
	a.vm.typing.calls.Cancel(key)
	sess.pausedForUser, sess.hostPaused = true, true
	sess.status = "paused_for_user"
	sess.message = i18n.T(loc, "agent.session.paused_by_user")
	a.sessions.mu.Unlock()

	a.syncTakeoverTargets()
	mgr := a.currentPlugins().pluginMgr
	if mgr != nil {
		notifySession(a, mgr, nil, sess, "session/paused", map[string]any{"reason": "user_paused"})
		if mgr.Broker() != nil {
			mgr.Broker().Audit(sess.pluginID, "SESSION_PAUSE", key)
		}
	}
	a.refreshAgentSessionVisuals(key)
	a.emitStateChangedScope("session")
	return nil
}

// ResumeAgentSession clears a takeover or paused_for_user hold on the VM,
// restores any session input lock, and notifies the owning Sidecar (`session/resumed`).
func (a *App) ResumeAgentSession(driverID, name string) error {
	return a.resumeAgentSessionGuarded(nil, driverID, name, nil)
}

func (a *App) handlePhysicalUserTakeover(vmKey, reason string) {
	now := time.Now()
	a.mu.Lock()
	pauseSec := a.cfg.EffectiveAgentTakeoverPauseSec()
	mgr := a.pluginMgr
	a.mu.Unlock()

	a.sessions.mu.Lock()
	sess := a.sessions.active[vmKey]
	if sess == nil {
		a.sessions.mu.Unlock()
		return
	}
	// Only the user's preference can turn physical input into an indefinite
	// hold. Explicit host and session pauses remain independent.
	manual := pauseSec == 0
	wasPaused := sess.takeoverPaused
	a.vm.typing.calls.Cancel(vmKey)
	sess.takeoverPaused = true
	if manual {
		sess.takeoverUntil = time.Time{}
		sess.pausedForUser, sess.hostPaused = true, true
	} else {
		sess.takeoverUntil = now.Add(time.Duration(pauseSec) * time.Second)
	}
	a.sessions.mu.Unlock()

	if mgr != nil {
		notifySession(a, mgr, nil, sess, "console/userTakeover", map[string]any{
			"reason":        reason,
			"manual_resume": manual,
			"pause_seconds": pauseSec,
		})
		if !wasPaused && mgr.Broker() != nil {
			mgr.Broker().Audit(sess.pluginID, "SESSION_TAKEOVER", vmKey+" "+reason)
		}
	}
	a.refreshAgentSessionVisuals(vmKey)
	a.emitStateChangedScope("session")
}

func notifySession(a *App, mgr *plugin.Manager, guard *controlResumeGuard, owner *agentSession, method string, params map[string]any) {
	if guard == nil {
		guard = a.capturePluginGenGuard(mgr)
	}
	key, id := owner.vmKey, owner.pluginID
	params["vm"] = key
	agent.Notify(mgr, id, method, params, func() bool {
		a.sessions.mu.Lock()
		defer a.sessions.mu.Unlock()
		current := a.sessions.active[key]
		valid := current == owner
		if method == "session/stopped" {
			valid = current == nil || current.pluginID != id
		}
		return valid && a.verifyControlResumeGuard(guard) == nil
	})
}

func hostHold(s *agentSession) string {
	if s.takeoverPaused && (s.takeoverUntil.IsZero() || time.Now().Before(s.takeoverUntil)) {
		return "user_takeover"
	}
	if s.hostPaused {
		return "session_paused"
	}
	return ""
}

func (a *App) checkUserTakeover(vmKey, vmName string, request ...context.Context) error {
	a.sessions.mu.Lock()
	sess := a.sessions.active[vmKey]
	if sess == nil {
		a.sessions.mu.Unlock()
		return nil
	}
	code := hostHold(sess)
	expired := sess.takeoverPaused && code != "user_takeover"
	if expired {
		sess.takeoverPaused, sess.takeoverUntil = false, time.Time{}
	}
	if code == "" && sess.pausedForUser {
		code = "session_paused"
	}
	a.sessions.mu.Unlock()
	if expired {
		a.refreshAgentSessionVisuals(vmKey, request...)
	}
	if code != "" {
		return a.computerUseHostError(code, "err.computer_use."+code, i18n.Vars{"name": vmName})
	}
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

func (a *App) syncTakeoverTargets(request ...context.Context) {
	ctx := sessionRequest(request...)
	if _, ok := ctx.Deadline(); !ok && ctx.Err() == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
	}
	if ctx.Err() == nil {
		syncTargets(a, ctx, true)
	}
}

func syncTargets(a *App, ctx context.Context, refresh bool) {
	a.mu.Lock()
	hasWindow := a.ctx != nil
	a.mu.Unlock()
	if !hasWindow {
		return
	}
	order := a.vm.scanner.Next()
	sessions := a.activeAgentSessions()
	var live map[string]driver.VMListItem
	var source vmsvc.Observation
	if refresh && len(sessions) > 0 && ctx.Err() == nil {
		scan := readSnapshot(a, ctx)
		if scan.Err == nil && ctx.Err() == nil {
			live, source = scan.Live, scan.Observation
			if live == nil {
				live = vmsvc.Index(scan.Rows)
			}
		}
	}
	applyTakeoverTargets(a, sessions, live, source, order)
}

// Serialize the native write as well as its version check. Never hold the
// session or inventory lock while the hook starts or stops.
func applyTakeoverTargets(a *App, sessions []AgentSessionView, live map[string]driver.VMListItem, source vmsvc.Observation, order uint64) {
	a.sessions.publishMu.Lock()
	defer a.sessions.publishMu.Unlock()
	if order < a.sessions.rulesOrder {
		return
	}
	var rows []driver.VMListItem
	a.mu.Lock()
	key, p := inventoryKeyLocked(a), a.vm.preview
	if live == nil || source.Key != key || source.Order < max(a.vm.observed.Order, p.Order) {
		if source.Order == order {
			a.mu.Unlock()
			return
		}
		live, source = nil, vmsvc.Observation{}
		if p.Key == key && p.Order > a.vm.observed.Order && p.Err == nil && time.Since(p.Started) < pollBusy {
			live, rows, source = p.Live, p.Rows, p.Observation
		} else if a.vm.pollFresh() && a.vm.lastVMListErr == nil && a.vm.observed.Key == key {
			live, rows, source = a.vm.live, a.vm.lastVMs, a.vm.observed
		}
	}
	a.mu.Unlock()
	if live == nil && source.Order != 0 {
		live = vmsvc.Index(rows)
	}
	a.sessions.rulesOrder = order
	targets := make(map[uint32]host.TakeoverTarget, len(sessions))
	a.sessions.mu.Lock()
	if a.sessions.shuttingDown {
		a.sessions.mu.Unlock()
		return
	}
	for _, s := range sessions {
		session := a.sessions.active[s.VMKey]
		if session == nil || session.pluginID != s.PluginID || session.takeoverPolicy != s.TakeoverPolicy {
			continue
		}
		pid := uint32(live[s.VMKey].RunningPID())
		// A successful empty inventory or a row without a running PID
		// positively removes the previous target. Only an unavailable scan
		// or an even newer direct binding can fall back to the session.
		if live == nil || source.Order < session.lastPIDOrder {
			pid = session.lastOverlayPID
		} else {
			recordSessionPID(session, pid, source.Order)
		}
		if pid == 0 {
			continue
		}
		// Overlay refresh can race a pause or end. Never restore a released input lock.
		locked := s.TakeoverPolicy == "lock"
		if locked && (!s.InputLocked || session.pausedForUser || session.takeoverPaused) {
			continue
		}
		targets[pid] = host.TakeoverTarget{VMKey: s.VMKey, LockInput: locked}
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

func (a *App) closeAgentSessions(shutdown bool) {
	a.sessions.publishMu.Lock()
	a.sessions.rulesOrder = a.vm.scanner.Next()
	a.sessions.mu.Lock()
	a.sessions.shuttingDown = a.sessions.shuttingDown || shutdown
	mon := a.sessions.takeoverMon
	a.sessions.takeoverMon = nil
	ov := a.sessions.overlay
	a.sessions.overlay = nil
	sessions := a.sessions.active
	a.sessions.active = nil
	a.sessions.completedOverlays = nil
	a.sessions.ephemeralVMAccess = nil
	a.sessions.mu.Unlock()
	a.sessions.publishMu.Unlock()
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
