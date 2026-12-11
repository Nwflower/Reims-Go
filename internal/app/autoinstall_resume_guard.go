package app

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/control"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/plugin"
)

// controlResumeGuard pins an externally requested (named-pipe) auto-install
// resume confirmation to the exact plugin manager, control generation,
// data-root generation, control session, and VM identity active when the user
// approved the prompt.
type controlResumeGuard struct {
	mgr          *plugin.Manager
	controlGen   uint64
	dataRootGen  uint64
	session      string
	sessionGen   uint64
	sessionGenOK bool
	vmRef        driver.VMRef
	vmDir        string
}

func (a *App) verifyControlResumeGuardLocked(guard *controlResumeGuard) error {
	if guard == nil {
		return nil
	}
	if a.shell.shuttingDown {
		return control.ErrHostShuttingDown
	}
	if a.shell.pluginsReloading || a.shell.migratingData {
		return control.ErrHostNotReady
	}
	if a.pluginMgr == nil || a.pluginMgr != guard.mgr || a.shell.controlGen != guard.controlGen || a.shell.dataRootGen != guard.dataRootGen {
		return control.ErrHostNotReady
	}
	if guard.sessionGenOK {
		if guard.sessionGen != a.shell.controlGen {
			return control.ErrHostNotReady
		}
	} else if guard.session != "" && a.shell.controlServer != nil {
		if boundGen, ok := a.shell.controlServer.SessionGeneration(guard.session); !ok || boundGen != guard.controlGen {
			return control.ErrHostNotReady
		}
	}
	return nil
}

func (a *App) verifyControlResumeGuard(guard *controlResumeGuard) error {
	if guard == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.verifyControlResumeGuardLocked(guard)
}

// grantEphemeralVMAccessGuarded atomically verifies guard and writes the
// ephemeral VM access grant while holding sessions.mu -> App.mu so no
// concurrent reload/data-root bump can interleave between check and write.
// Returns the unique grant token used for exact-instance rollback.
func (a *App) grantEphemeralVMAccessGuarded(pluginID, vmKey string, guard *controlResumeGuard) (uint64, error) {
	a.sessions.mu.Lock()
	defer a.sessions.mu.Unlock()
	if guard != nil {
		a.mu.Lock()
		if gerr := a.verifyControlResumeGuardLocked(guard); gerr != nil {
			a.mu.Unlock()
			return 0, gerr
		}
		token := a.writeEphemeralVMAccessLocked(pluginID, vmKey)
		a.mu.Unlock()
		return token, nil
	}
	return a.writeEphemeralVMAccessLocked(pluginID, vmKey), nil
}

func (a *App) writeEphemeralVMAccessLocked(pluginID, vmKey string) uint64 {
	if a.sessions.ephemeralVMAccess == nil {
		a.sessions.ephemeralVMAccess = map[string]map[string]uint64{}
	}
	if a.sessions.ephemeralVMAccess[pluginID] == nil {
		a.sessions.ephemeralVMAccess[pluginID] = map[string]uint64{}
	}
	a.sessions.ephemeralSeq++
	token := a.sessions.ephemeralSeq
	a.sessions.ephemeralVMAccess[pluginID][vmKey] = token
	return token
}

// revokeEphemeralVMAccessGuarded atomically verifies guard and revokes only the
// exact grant token written by this request (never deleting a grant written by
// a newer generation or another concurrent request).
func (a *App) revokeEphemeralVMAccessGuarded(pluginID, vmKey string, token uint64, guard *controlResumeGuard) {
	a.sessions.mu.Lock()
	defer a.sessions.mu.Unlock()
	if guard != nil {
		a.mu.Lock()
		if a.verifyControlResumeGuardLocked(guard) != nil {
			a.mu.Unlock()
			return
		}
		a.deleteEphemeralVMAccessTokenLocked(pluginID, vmKey, token)
		a.mu.Unlock()
		return
	}
	a.deleteEphemeralVMAccessTokenLocked(pluginID, vmKey, token)
}

func (a *App) deleteEphemeralVMAccessTokenLocked(pluginID, vmKey string, token uint64) {
	m := a.sessions.ephemeralVMAccess[pluginID]
	if m == nil {
		return
	}
	cur, ok := m[vmKey]
	if !ok || (token != 0 && cur != token) {
		return
	}
	delete(m, vmKey)
	if len(m) == 0 {
		delete(a.sessions.ephemeralVMAccess, pluginID)
	}
}

// grantProtectedPhaseGuarded atomically verifies guard and records the
// protected-phase grant while holding confirm.mu -> App.mu. Returns the unique
// grant token used for exact-instance rollback.
func (a *App) grantProtectedPhaseGuarded(pinnedMgr *plugin.Manager, pluginID, vmKey, phase string, durationMinutes int, untilPhaseExit bool, guard *controlResumeGuard) (uint64, error) {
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
	key := phaseGrantKey{pluginID: pluginID, vmKey: vmKey}
	a.confirm.mu.Lock()
	if guard != nil {
		a.mu.Lock()
		if gerr := a.verifyControlResumeGuardLocked(guard); gerr != nil {
			a.mu.Unlock()
			a.confirm.mu.Unlock()
			return 0, gerr
		}
		a.confirm.grantSeq++
		grant.token = a.confirm.grantSeq
		if a.confirm.protectedPhaseGrants == nil {
			a.confirm.protectedPhaseGrants = map[phaseGrantKey]protectedPhaseGrant{}
		}
		a.confirm.protectedPhaseGrants[key] = grant
		a.mu.Unlock()
	} else {
		if broker == nil {
			a.mu.Lock()
			if a.pluginMgr != nil {
				broker = a.pluginMgr.Broker()
			}
			a.mu.Unlock()
		}
		a.confirm.grantSeq++
		grant.token = a.confirm.grantSeq
		if a.confirm.protectedPhaseGrants == nil {
			a.confirm.protectedPhaseGrants = map[phaseGrantKey]protectedPhaseGrant{}
		}
		a.confirm.protectedPhaseGrants[key] = grant
	}
	a.confirm.mu.Unlock()
	if broker != nil {
		scope := fmt.Sprintf("%s:%dm", phase, durationMinutes)
		if untilPhaseExit {
			scope = phase + ":until_phase_exit"
		}
		broker.Audit(pluginID, "PHASE_AUTH_GRANTED", vmKey+" "+scope)
	}
	a.refreshAgentSessionVisuals(vmKey)
	return grant.token, nil
}

// revokeProtectedPhaseGuarded atomically verifies guard and revokes only the
// exact protected-phase grant token written by this request while holding
// confirm.mu -> App.mu.
func (a *App) revokeProtectedPhaseGuarded(pinnedMgr *plugin.Manager, pluginID, vmKey, reason string, token uint64, guard *controlResumeGuard) {
	key := phaseGrantKey{pluginID: pluginID, vmKey: vmKey}
	var broker *plugin.Broker
	if pinnedMgr != nil {
		broker = pinnedMgr.Broker()
	}
	revoked := false
	a.confirm.mu.Lock()
	if guard != nil {
		a.mu.Lock()
		if a.verifyControlResumeGuardLocked(guard) == nil {
			if g, ok := a.confirm.protectedPhaseGrants[key]; ok && (token == 0 || g.token == token) {
				delete(a.confirm.protectedPhaseGrants, key)
				revoked = !g.denied
			}
		}
		a.mu.Unlock()
	} else {
		if broker == nil {
			a.mu.Lock()
			if a.pluginMgr != nil {
				broker = a.pluginMgr.Broker()
			}
			a.mu.Unlock()
		}
		if g, ok := a.confirm.protectedPhaseGrants[key]; ok && (token == 0 || g.token == token) {
			delete(a.confirm.protectedPhaseGrants, key)
			revoked = !g.denied
		}
	}
	a.confirm.mu.Unlock()
	if revoked && broker != nil {
		broker.Audit(pluginID, "PHASE_AUTH_REVOKED", vmKey+" "+reason)
	}
}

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

// beginAutoInstallResumedSessionGuarded atomically verifies guard, establishes
// (or updates) the resumed auto-install session, applies its secret/credential
// settings, and arms its session watcher under a single sessions.mu -> App.mu
// critical section so a stale resume can never mutate or watch a newer
// generation's session.
func (a *App) beginAutoInstallResumedSessionGuarded(
	mgr *plugin.Manager,
	pluginID string,
	vm driver.VMInfo,
	label, stage, secretKey string,
	saveUnlock bool,
	guard *controlResumeGuard,
) (context.Context, uint64, bool, error) {
	key := vm.Ref().Key()
	pName := a.pluginDisplayName(mgr, pluginID)
	secretKey = strings.TrimSpace(secretKey)
	sctx, cancel := context.WithCancel(context.Background())

	type replacedSessionSnapshot struct {
		pluginID       string
		vmKey          string
		watchCancel    context.CancelFunc
		cancel         context.CancelFunc
		ephemeralGrant bool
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

	applyLocked := func() {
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
			if vm.Directory != "" && existing.vmDir == "" {
				existing.vmDir = vm.Directory
			}
			existing.isAutoInstall = true
			existing.secretSetting = secretKey
			existing.saveUnlockCredential = saveUnlock
			unbound = existing.lastOverlayPID == 0
			if unbound && existing.unboundSince.IsZero() {
				existing.unboundSince = time.Now()
			}
			prevWatchCancel = existing.watchCancel
			existing.watchGen++
			watchGen = existing.watchGen
			var wcancel context.CancelFunc
			watchCtx, wcancel = context.WithCancel(existing.ctx)
			existing.watchCancel = wcancel
			target = existing
			return
		} else if existing != nil {
			prevSnap = &replacedSessionSnapshot{
				pluginID:       existing.pluginID,
				vmKey:          existing.vmKey,
				watchCancel:    existing.watchCancel,
				cancel:         existing.cancel,
				ephemeralGrant: existing.ephemeralGrant,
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
			ephemeralGrant:       true,
			isAutoInstall:        true,
			secretSetting:        secretKey,
			saveUnlockCredential: saveUnlock,
			ctx:                  sctx,
			cancel:               cancel,
			watchGen:             1,
		}
		var wcancel context.CancelFunc
		watchCtx, wcancel = context.WithCancel(sess.ctx)
		sess.watchCancel = wcancel
		watchGen = sess.watchGen
		a.sessions.active[key] = sess
		target = sess
		created = true
		unbound = true
	}

	a.sessions.mu.Lock()
	if guard != nil {
		a.mu.Lock()
		if gerr := a.verifyControlResumeGuardLocked(guard); gerr != nil {
			a.mu.Unlock()
			a.sessions.mu.Unlock()
			cancel()
			return nil, 0, false, gerr
		}
		applyLocked()
		a.mu.Unlock()
	} else {
		applyLocked()
	}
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
		a.revokeProtectedPhaseForPluginVM(prevSnap.pluginID, prevSnap.vmKey, "session_replaced")
		if prevSnap.ephemeralGrant {
			a.revokeEphemeralVMAccess(prevSnap.pluginID, prevSnap.vmKey)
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
