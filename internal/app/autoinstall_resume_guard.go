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

type phaseGrantKey struct {
	pluginID string
	vmKey    string
}

type protectedPhaseGrant struct {
	token          uint64
	controlGen     uint64
	pluginID       string
	vmKey          string
	phase          string
	grantedAt      time.Time
	expiresAt      time.Time
	untilPhaseExit bool
	denied         bool
}

func (g protectedPhaseGrant) isActive(now time.Time) bool {
	if g.denied {
		return false
	}
	if g.untilPhaseExit {
		return true
	}
	return !g.expiresAt.IsZero() && now.Before(g.expiresAt)
}

func (g protectedPhaseGrant) isDeniedActive(now time.Time) bool {
	if !g.denied {
		return false
	}
	return g.expiresAt.IsZero() || now.Before(g.expiresAt)
}

// controlResumeGuard pins an externally requested (named-pipe) auto-install
// operation to the exact plugin manager, control generation, data-root
// generation, control session, and VM identity active when it was admitted.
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

// grantEphemeralVMAccessGuarded atomically verifies guard and writes a
// generation-pinned ephemeral VM access grant while holding sessions.mu ->
// App.mu so no concurrent reload/data-root bump can interleave between check
// and write. Returns the unique grant token used for exact-instance rollback.
func (a *App) grantEphemeralVMAccessGuarded(pluginID, vmKey string, guard *controlResumeGuard) (uint64, error) {
	a.sessions.mu.Lock()
	defer a.sessions.mu.Unlock()
	a.mu.Lock()
	if guard != nil {
		if gerr := a.verifyControlResumeGuardLocked(guard); gerr != nil {
			a.mu.Unlock()
			return 0, gerr
		}
	}
	token := a.writeEphemeralVMAccessLocked(pluginID, vmKey, a.shell.controlGen)
	a.mu.Unlock()
	return token, nil
}

func (a *App) writeEphemeralVMAccessLocked(pluginID, vmKey string, controlGen uint64) uint64 {
	if a.sessions.ephemeralVMAccess == nil {
		a.sessions.ephemeralVMAccess = map[string]map[string]ephemeralAccessGrant{}
	}
	if a.sessions.ephemeralVMAccess[pluginID] == nil {
		a.sessions.ephemeralVMAccess[pluginID] = map[string]ephemeralAccessGrant{}
	}
	a.sessions.ephemeralSeq++
	token := a.sessions.ephemeralSeq
	a.sessions.ephemeralVMAccess[pluginID][vmKey] = ephemeralAccessGrant{
		token:      token,
		controlGen: controlGen,
	}
	return token
}

// revokeEphemeralVMAccessGuarded cleans up an ephemeral grant. When token != 0,
// deletion matches only that globally unique token even if a reload advanced
// generations (so orphaned pre-session records are always removed without ever
// touching a newer generation's grant). When token == 0 and guard != nil,
// deletion is gated atomically on guard under sessions.mu -> App.mu.
func (a *App) revokeEphemeralVMAccessGuarded(pluginID, vmKey string, token uint64, guard *controlResumeGuard) {
	a.sessions.mu.Lock()
	defer a.sessions.mu.Unlock()
	if token == 0 && guard != nil {
		a.mu.Lock()
		if a.verifyControlResumeGuardLocked(guard) != nil {
			a.mu.Unlock()
			return
		}
		a.deleteEphemeralVMAccessTokenLocked(pluginID, vmKey, 0)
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
	if !ok || (token != 0 && cur.token != token) {
		return
	}
	delete(m, vmKey)
	if len(m) == 0 {
		delete(a.sessions.ephemeralVMAccess, pluginID)
	}
}

// grantProtectedPhaseGuarded atomically verifies guard and records a
// generation-pinned protected-phase grant while holding confirm.mu -> App.mu.
// Returns the unique grant token used for exact-instance rollback.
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
	a.mu.Lock()
	if guard != nil {
		if gerr := a.verifyControlResumeGuardLocked(guard); gerr != nil {
			a.mu.Unlock()
			a.confirm.mu.Unlock()
			return 0, gerr
		}
	} else if broker == nil && a.pluginMgr != nil {
		broker = a.pluginMgr.Broker()
	}
	a.confirm.grantSeq++
	grant.token = a.confirm.grantSeq
	grant.controlGen = a.shell.controlGen
	if a.confirm.protectedPhaseGrants == nil {
		a.confirm.protectedPhaseGrants = map[phaseGrantKey]protectedPhaseGrant{}
	}
	a.confirm.protectedPhaseGrants[key] = grant
	a.mu.Unlock()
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

// revokeProtectedPhaseGuarded revokes a protected-phase grant. When token != 0,
// deletion matches only that globally unique token even if a reload advanced
// generations, so orphaned grants are cleaned up without touching a newer
// generation's grant. When token == 0 and guard != nil, deletion is gated
// atomically on guard under confirm.mu -> App.mu.
func (a *App) revokeProtectedPhaseGuarded(pinnedMgr *plugin.Manager, pluginID, vmKey, reason string, token uint64, guard *controlResumeGuard) {
	key := phaseGrantKey{pluginID: pluginID, vmKey: vmKey}
	var broker *plugin.Broker
	if pinnedMgr != nil {
		broker = pinnedMgr.Broker()
	}
	revoked := false
	a.confirm.mu.Lock()
	if token == 0 && guard != nil {
		a.mu.Lock()
		if a.verifyControlResumeGuardLocked(guard) == nil {
			if g, ok := a.confirm.protectedPhaseGrants[key]; ok {
				delete(a.confirm.protectedPhaseGrants, key)
				revoked = !g.denied
			}
		}
		a.mu.Unlock()
	} else {
		if broker == nil && guard == nil {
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

func (a *App) revokeProtectedPhaseForVMGuarded(pinnedMgr *plugin.Manager, vmKey, reason string, guard *controlResumeGuard) {
	var broker *plugin.Broker
	if pinnedMgr != nil {
		broker = pinnedMgr.Broker()
	}
	var revoked []protectedPhaseGrant
	a.confirm.mu.Lock()
	if guard != nil {
		a.mu.Lock()
		if a.verifyControlResumeGuardLocked(guard) != nil {
			a.mu.Unlock()
			a.confirm.mu.Unlock()
			return
		}
		for k, g := range a.confirm.protectedPhaseGrants {
			if k.vmKey == vmKey {
				revoked = append(revoked, g)
				delete(a.confirm.protectedPhaseGrants, k)
			}
		}
		for k := range a.confirm.protectedPhaseInFlight {
			if k.vmKey == vmKey {
				delete(a.confirm.protectedPhaseInFlight, k)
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
		for k, g := range a.confirm.protectedPhaseGrants {
			if k.vmKey == vmKey {
				revoked = append(revoked, g)
				delete(a.confirm.protectedPhaseGrants, k)
			}
		}
		for k := range a.confirm.protectedPhaseInFlight {
			if k.vmKey == vmKey {
				delete(a.confirm.protectedPhaseInFlight, k)
			}
		}
	}
	a.confirm.mu.Unlock()
	if broker != nil {
		for _, g := range revoked {
			if !g.denied {
				broker.Audit(g.pluginID, "PHASE_AUTH_REVOKED", vmKey+" "+reason)
			}
		}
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

// stopAgentSessionGuarded atomically verifies guard (when non-nil) and detaches
// the active session under sessions.mu -> App.mu so a stale control stop can
// never cancel a newer generation's session or revoke its grants.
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
		if mgr != nil {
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
// (or updates) the resumed auto-install session, applies its secret/credential
// settings, and arms a globally unique session watcher under a single
// sessions.mu -> App.mu critical section so a stale resume can never mutate or
// watch a newer generation's session.
func (a *App) beginAutoInstallResumedSessionGuarded(
	mgr *plugin.Manager,
	pluginID string,
	vm driver.VMInfo,
	label, stage, secretKey string,
	saveUnlock bool,
	ephemeralToken, phaseToken uint64,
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

	applyLocked := func(curGen uint64) {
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
			if ephemeralToken != 0 {
				existing.ephemeralToken = ephemeralToken
			}
			if phaseToken != 0 {
				existing.phaseToken = phaseToken
			}
			existing.controlGen = curGen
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
			a.sessions.nextWatchID++
			watchGen = a.sessions.nextWatchID
			existing.watchGen = watchGen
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
				ephemeralToken: existing.ephemeralToken,
				phaseToken:     existing.phaseToken,
				secretSetting:  existing.secretSetting,
			}
		}
		now := time.Now()
		a.sessions.nextWatchID++
		watchGen = a.sessions.nextWatchID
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
			ephemeralToken:       ephemeralToken,
			phaseToken:           phaseToken,
			isAutoInstall:        true,
			secretSetting:        secretKey,
			saveUnlockCredential: saveUnlock,
			ctx:                  sctx,
			cancel:               cancel,
			watchGen:             watchGen,
		}
		var wcancel context.CancelFunc
		watchCtx, wcancel = context.WithCancel(sess.ctx)
		sess.watchCancel = wcancel
		a.sessions.active[key] = sess
		target = sess
		created = true
		unbound = true
	}

	a.sessions.mu.Lock()
	a.mu.Lock()
	if guard != nil {
		if gerr := a.verifyControlResumeGuardLocked(guard); gerr != nil {
			a.mu.Unlock()
			a.sessions.mu.Unlock()
			cancel()
			return nil, 0, false, gerr
		}
	}
	applyLocked(a.shell.controlGen)
	a.mu.Unlock()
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
