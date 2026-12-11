package app

import (
	"context"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/control"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/plugin"
)

// resumeAgentSessionGuarded atomically verifies guard and mutates the active
// agent session state while holding sessions.mu -> App.mu, notifying the
// guard-pinned plugin manager only after commit.
func (a *App) resumeAgentSessionGuarded(pinnedMgr *plugin.Manager, driverID, name string, guard *controlResumeGuard) error {
	key := vmKeyForDriver(driverID, name)
	var pluginID string
	found := false
	a.sessions.mu.Lock()
	if guard != nil {
		a.mu.Lock()
		if gerr := a.verifyControlResumeGuardLocked(guard); gerr != nil {
			a.mu.Unlock()
			a.sessions.mu.Unlock()
			return gerr
		}
		if sess := a.sessions.active[key]; sess != nil {
			clearAgentSessionPauseLocked(sess)
			pluginID = sess.pluginID
			found = true
		}
		a.mu.Unlock()
	} else if sess := a.sessions.active[key]; sess != nil {
		clearAgentSessionPauseLocked(sess)
		pluginID = sess.pluginID
		found = true
	}
	a.sessions.mu.Unlock()
	if !found {
		return nil
	}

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

func clearAgentSessionPauseLocked(sess *agentSession) {
	sess.takeoverPaused = false
	sess.takeoverUntil = time.Time{}
	sess.pausedForUser = false
	sess.hostPaused = false
	if sess.status == "paused_for_user" {
		sess.status = "running"
		sess.message = ""
	}
}

// stopAgentSessionGuarded atomically verifies guard (when non-nil) and detaches
// the active session under sessions.mu -> App.mu so a stale control stop can
// never cancel a newer generation's session, revoke its grants, or persist
// stale state through an outgoing plugin manager after reload.
func (a *App) stopAgentSessionGuarded(pinnedMgr *plugin.Manager, driverID, name string, guard *controlResumeGuard) error {
	key := vmKeyForDriver(driverID, name)
	var (
		sess         *agentSession
		completedEnt completedOverlayEntry
		hadCompleted bool
		ov           interface{ Remove(string) }
	)
	a.sessions.mu.Lock()
	if guard != nil {
		a.mu.Lock()
		if gerr := a.verifyControlResumeGuardLocked(guard); gerr != nil {
			a.mu.Unlock()
			a.sessions.mu.Unlock()
			return gerr
		}
		sess = a.sessions.active[key]
		if sess != nil {
			delete(a.sessions.active, key)
			if sess.ephemeralGrant {
				a.deleteEphemeralVMAccessTokenLocked(sess.pluginID, key, sess.ephemeralToken)
			}
		}
		completedEnt, hadCompleted = a.sessions.completedOverlays[key]
		delete(a.sessions.completedOverlays, key)
		if a.sessions.overlay != nil {
			ov = a.sessions.overlay
		}
		a.mu.Unlock()
	} else {
		sess = a.sessions.active[key]
		if sess != nil {
			delete(a.sessions.active, key)
			if sess.ephemeralGrant {
				a.deleteEphemeralVMAccessTokenLocked(sess.pluginID, key, sess.ephemeralToken)
			}
		}
		completedEnt, hadCompleted = a.sessions.completedOverlays[key]
		delete(a.sessions.completedOverlays, key)
		if a.sessions.overlay != nil {
			ov = a.sessions.overlay
		}
	}
	a.sessions.mu.Unlock()

	if sess != nil && sess.phaseToken != 0 {
		a.revokeProtectedPhaseGuarded(pinnedMgr, sess.pluginID, key, "user_stopped", sess.phaseToken, guard)
	} else {
		a.revokeProtectedPhaseForVMGuarded(pinnedMgr, key, "user_stopped", guard)
	}
	if ov != nil {
		ov.Remove(key)
	}
	a.syncTakeoverTargets()

	mgr := pinnedMgr
	if mgr == nil && guard == nil {
		a.mu.Lock()
		mgr = a.pluginMgr
		a.mu.Unlock()
	}

	restoreGuide := false
	if sess != nil {
		sess.cancel()
		if mgr != nil && a.verifyControlResumeGuard(guard) == nil {
			if sess.secretSetting != "" && !a.hasActiveAgentSession(key) {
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

// stopAutoInstallFromControl pins a named-pipe `stop` request to the host
// generation active at entry so a concurrent reload cannot cause an old-gen
// stop request to cancel a new generation's session or call a new pluginMgr.
func (a *App) stopAutoInstallFromControl(ctx context.Context, pluginID, driverID, vmName string) error {
	sessionGen, sessionGenOK := control.SessionGenFrom(ctx)
	a.mu.Lock()
	guard := &controlResumeGuard{
		mgr:          a.pluginMgr,
		controlGen:   a.shell.controlGen,
		dataRootGen:  a.shell.dataRootGen,
		session:      control.SessionFrom(ctx),
		sessionGen:   sessionGen,
		sessionGenOK: sessionGenOK,
	}
	err := a.verifyControlResumeGuardLocked(guard)
	a.mu.Unlock()
	if err != nil {
		return err
	}
	if err := a.stopAgentSessionGuarded(guard.mgr, driverID, vmName, guard); err != nil {
		return err
	}
	if err := a.verifyControlResumeGuard(guard); err != nil {
		return err
	}
	provider, perr := a.resolveAutoInstallerProviderFrom(guard.mgr, pluginID, "macos")
	if perr != nil {
		return nil
	}
	vmKeyStr := vmKeyForDriver(driverID, vmName)
	secretSetting := strings.TrimSpace(provider.SecretSetting)
	if validatePluginSecretSetting(guard.mgr, provider.PluginID, secretSetting) == nil {
		if a.verifyControlResumeGuard(guard) == nil && !a.hasActiveAgentSession(vmKeyStr) {
			_ = guard.mgr.SetSettings(provider.PluginID, vmKeyStr, map[string]any{secretSetting: ""})
		}
	}
	if err := a.verifyControlResumeGuard(guard); err != nil {
		return err
	}
	stopCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_ = guard.mgr.CallSidecar(stopCtx, provider.PluginID, "autoinstall/stop", map[string]any{"vm": vmKeyStr}, nil)
	return nil
}

// finishAutoInstallSessionForWatch atomically verifies watchID (a globally
// unique monotonic watcher ID across all sessions), updates status/message,
// detaches the session, and revokes its ephemeral grant inside a single
// sessions.mu critical section so a stale watcher can never revoke a newer
// session's grants or end a replacement session.
func (a *App) finishAutoInstallSessionForWatch(
	mgr *plugin.Manager,
	pluginID, vmKey string,
	watchID uint64,
	secretSetting string,
	clearSecret bool,
	status, message, reason string,
	completed bool,
) bool {
	a.sessions.mu.Lock()
	sess := a.sessions.active[vmKey]
	if sess == nil || (pluginID != "" && sess.pluginID != pluginID) || sess.watchGen != watchID {
		a.sessions.mu.Unlock()
		return false
	}
	if status != "" {
		sess.status = status
	}
	if msg := strings.TrimSpace(message); msg != "" {
		sess.message = msg
	}
	delete(a.sessions.active, vmKey)
	a.deleteEphemeralVMAccessTokenLocked(sess.pluginID, vmKey, sess.ephemeralToken)
	a.sessions.mu.Unlock()

	if mgr != nil && secretSetting != "" && (clearSecret || !completed) && !a.hasActiveAgentSession(vmKey) {
		_ = mgr.SetSettings(sess.pluginID, vmKey, map[string]any{secretSetting: ""})
	}
	a.finalizeEndedAgentSession(mgr, sess, vmKey, reason, completed)
	return true
}

// beginAutoInstallResumedSessionGuarded atomically verifies guard, establishes
// (or updates) the resumed auto-install session, syncs live ephemeral/phase
// grant tokens, applies its secret/credential settings, and arms a globally
// unique session watcher under a single sessions.mu -> confirm.mu -> App.mu
// critical section so a stale resume can never mutate or watch a newer
// generation's session or overwrite re-issued grant tokens.
func (a *App) beginAutoInstallResumedSessionGuarded(
	mgr *plugin.Manager,
	pluginID string,
	vm driver.VMInfo,
	label, stage, secretKey string,
	saveUnlock bool,
	guard *controlResumeGuard,
) (context.Context, uint64, bool, error) {
	return a.beginAutoInstallSessionGuarded(mgr, pluginID, vm, label, stage, "", secretKey, saveUnlock, true, guard)
}

// beginAutoInstallStartedSessionGuarded atomically verifies guard, establishes
// (or updates) the started auto-install session, syncs live ephemeral/phase
// grant tokens, and applies mode/secret settings under a single
// sessions.mu -> confirm.mu -> App.mu critical section.
func (a *App) beginAutoInstallStartedSessionGuarded(
	mgr *plugin.Manager,
	pluginID string,
	vm driver.VMInfo,
	label, stage, mode, secretKey string,
	saveUnlock bool,
	guard *controlResumeGuard,
) error {
	_, _, _, err := a.beginAutoInstallSessionGuarded(mgr, pluginID, vm, label, stage, mode, secretKey, saveUnlock, false, guard)
	return err
}

func (a *App) beginAutoInstallSessionGuarded(
	mgr *plugin.Manager,
	pluginID string,
	vm driver.VMInfo,
	label, stage, mode, secretKey string,
	saveUnlock bool,
	armWatch bool,
	guard *controlResumeGuard,
) (context.Context, uint64, bool, error) {
	key := vm.Ref().Key()
	pName := a.pluginDisplayName(mgr, pluginID)
	mode = strings.ToLower(strings.TrimSpace(mode))
	secretKey = strings.TrimSpace(secretKey)
	sctx, cancel := context.WithCancel(context.Background())

	type replacedSessionSnapshot struct {
		pluginID       string
		vmKey          string
		watchCancel    context.CancelFunc
		cancel         context.CancelFunc
		ephemeralGrant bool
		ephemeralToken uint64
		phaseToken     uint64
		secretSetting  string
	}
	var (
		prevSnap        *replacedSessionSnapshot
		prevWatchCancel context.CancelFunc
		target          *agentSession
		created         bool
		unbound         bool
		watchCtx        context.Context
		watchGen        uint64
	)

	applyLocked := func(curGen, liveEphToken, livePhaseToken uint64) {
		if a.sessions.active == nil {
			a.sessions.active = map[string]*agentSession{}
		}
		delete(a.sessions.completedOverlays, key)
		if existing := a.sessions.active[key]; existing != nil && existing.pluginID == pluginID {
			if label != "" {
				existing.label = label
			}
			if stage != "" {
				existing.stage = stage
			}
			existing.takeoverPolicy = "lock"
			existing.ephemeralGrant = true
			if liveEphToken != 0 {
				existing.ephemeralToken = liveEphToken
			}
			if livePhaseToken != 0 {
				existing.phaseToken = livePhaseToken
			}
			existing.controlGen = curGen
			if vm.Directory != "" && existing.vmDir == "" {
				existing.vmDir = vm.Directory
			}
			existing.isAutoInstall = true
			if mode != "" {
				existing.autoInstallMode = mode
			}
			existing.secretSetting = secretKey
			existing.saveUnlockCredential = saveUnlock
			unbound = existing.lastOverlayPID == 0
			if unbound && existing.unboundSince.IsZero() {
				existing.unboundSince = time.Now()
			}
			if armWatch {
				prevWatchCancel = existing.watchCancel
				a.sessions.nextWatchID++
				watchGen = a.sessions.nextWatchID
				existing.watchGen = watchGen
				var wcancel context.CancelFunc
				watchCtx, wcancel = context.WithCancel(existing.ctx)
				existing.watchCancel = wcancel
			}
			target = existing
			return
		} else if existing != nil {
			prevSnap = &replacedSessionSnapshot{
				pluginID:       existing.pluginID,
				vmKey:          existing.vmKey,
				watchCancel:    existing.watchCancel,
				cancel:         existing.cancel,
				ephemeralGrant: existing.ephemeralGrant,
				ephemeralToken: existing.ephemeralToken,
				phaseToken:     existing.phaseToken,
				secretSetting:  existing.secretSetting,
			}
		}
		now := time.Now()
		sess := &agentSession{
			vmKey:                key,
			driverID:             vm.DriverID,
			vmName:               vm.Name,
			vmDir:                vm.Directory,
			pluginID:             pluginID,
			pluginName:           pName,
			label:                label,
			stage:                stage,
			status:               "running",
			takeoverPolicy:       "lock",
			startedAt:            now,
			unboundSince:         now,
			controlGen:           curGen,
			ephemeralGrant:       true,
			ephemeralToken:       liveEphToken,
			phaseToken:           livePhaseToken,
			isAutoInstall:        true,
			autoInstallMode:      mode,
			secretSetting:        secretKey,
			saveUnlockCredential: saveUnlock,
			ctx:                  sctx,
			cancel:               cancel,
		}
		if armWatch {
			a.sessions.nextWatchID++
			watchGen = a.sessions.nextWatchID
			sess.watchGen = watchGen
			var wcancel context.CancelFunc
			watchCtx, wcancel = context.WithCancel(sess.ctx)
			sess.watchCancel = wcancel
		}
		a.sessions.active[key] = sess
		target = sess
		created = true
		unbound = true
	}

	a.sessions.mu.Lock()
	a.confirm.mu.Lock()
	a.mu.Lock()
	if guard != nil {
		if gerr := a.verifyControlResumeGuardLocked(guard); gerr != nil {
			a.mu.Unlock()
			a.confirm.mu.Unlock()
			a.sessions.mu.Unlock()
			cancel()
			return nil, 0, false, gerr
		}
	}
	curGen := a.shell.controlGen
	var liveEphToken uint64
	if a.sessions.ephemeralVMAccess != nil {
		if g, ok := a.sessions.ephemeralVMAccess[pluginID][key]; ok && g.controlGen == curGen {
			liveEphToken = g.token
		}
	}
	var livePhaseToken uint64
	if g, ok := a.confirm.protectedPhaseGrants[phaseGrantKey{pluginID: pluginID, vmKey: key}]; ok && !g.denied && g.controlGen == curGen {
		livePhaseToken = g.token
	}
	applyLocked(curGen, liveEphToken, livePhaseToken)
	a.mu.Unlock()
	a.confirm.mu.Unlock()
	a.sessions.mu.Unlock()

	if !created {
		cancel()
	}
	if prevWatchCancel != nil {
		prevWatchCancel()
	}
	if prevSnap != nil {
		if prevSnap.watchCancel != nil {
			prevSnap.watchCancel()
		}
		if prevSnap.cancel != nil {
			prevSnap.cancel()
		}
		if prevSnap.phaseToken != 0 {
			a.revokeProtectedPhaseGuarded(mgr, prevSnap.pluginID, prevSnap.vmKey, "session_replaced", prevSnap.phaseToken, nil)
		} else {
			a.revokeProtectedPhaseForPluginVM(prevSnap.pluginID, prevSnap.vmKey, "session_replaced")
		}
		if prevSnap.ephemeralGrant {
			a.revokeEphemeralVMAccessGuarded(prevSnap.pluginID, prevSnap.vmKey, prevSnap.ephemeralToken, nil)
		}
		if mgr != nil {
			if prevSnap.secretSetting != "" {
				_ = mgr.SetSettings(prevSnap.pluginID, prevSnap.vmKey, map[string]any{prevSnap.secretSetting: ""})
			}
			mgr.NotifySidecar(prevSnap.pluginID, "session/stopped", map[string]any{
				"vm":     prevSnap.vmKey,
				"reason": "session_replaced",
			})
			if mgr.Broker() != nil {
				mgr.Broker().Audit(prevSnap.pluginID, "SESSION_END", prevSnap.vmKey+" session_replaced")
			}
		}
	}
	if a.suppressInstallGuideForVM(vm.Name) {
		a.sessions.mu.Lock()
		if cur := a.sessions.active[key]; cur == target {
			cur.suppressedInstallGuide = true
		}
		a.sessions.mu.Unlock()
	}
	a.markInstallGuideRecheck(vm.Name)
	if created && mgr != nil && mgr.Broker() != nil {
		mgr.Broker().Audit(pluginID, "SESSION_BEGIN", key)
	}
	a.refreshAgentSessionVisuals(key)
	a.syncTakeoverTargets()
	if unbound {
		a.wakePoll()
	}
	a.emitStateChangedEvent()
	return watchCtx, watchGen, watchCtx != nil, nil
}

func (a *App) rollbackAutoInstallStart(mgr *plugin.Manager, pluginID string, vm driver.VMInfo, secretSetting string, ephemeralToken, phaseToken uint64, reason string, guard *controlResumeGuard) {
	vmKeyStr := vm.Ref().Key()
	if secretSetting != "" && a.verifyControlResumeGuard(guard) == nil {
		_ = mgr.SetSettings(pluginID, vmKeyStr, map[string]any{secretSetting: ""})
	}
	_ = a.stopAgentSessionGuarded(mgr, vm.DriverID, vm.Name, guard)
	a.revokeEphemeralVMAccessGuarded(pluginID, vmKeyStr, ephemeralToken, guard)
	a.revokeProtectedPhaseGuarded(mgr, pluginID, vmKeyStr, reason, phaseToken, guard)
}
