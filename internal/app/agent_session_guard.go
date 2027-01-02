package app

import (
	"context"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/control"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/plugin"
)

// resumeAgentSessionGuarded atomically verifies guard and mutates the active
// agent session state while holding sessions.mu -> App.mu, notifying the
// guard-pinned plugin manager only after commit.
func (a *App) resumeAgentSessionGuarded(pinnedMgr *plugin.Manager, driverID, name string, guard *controlResumeGuard) error {
	key := vmKeyForDriver(driverID, name)
	found := false
	a.sessions.mu.Lock()
	target := a.sessions.active[key]
	autoInstall := target != nil && target.isAutoInstall
	a.sessions.mu.Unlock()
	if autoInstall {
		ref, ok := driver.ParseVMRef(key)
		if !ok {
			return control.ErrHostNotReady
		}
		if _, err := a.autoInstallResumeVMContext(a.baseCtx(), ref.DriverID, ref.Name); err != nil {
			return err
		}
	}
	a.sessions.mu.Lock()
	gerr := a.withControlGuardLocked(guard, func() {
		if sess := a.sessions.active[key]; sess == target && sess != nil {
			clearAgentSessionPauseLocked(sess)
			found = true
		}
	})
	a.sessions.mu.Unlock()
	if gerr != nil || !found {
		return gerr
	}

	a.syncTakeoverTargets()
	mgr := pinnedMgr
	if mgr == nil && guard == nil {
		mgr = a.currentPlugins().pluginMgr
	}
	if mgr != nil {
		notifySession(a, mgr, guard, target, "session/resumed", map[string]any{})
		if mgr.Broker() != nil {
			mgr.Broker().Audit(target.pluginID, "SESSION_RESUME", key)
		}
	}
	a.refreshAgentSessionVisuals(key)
	a.emitStateChangedScope("session")
	return nil
}

func clearAgentSessionPauseLocked(sess *agentSession) {
	sess.takeoverPaused = false
	sess.takeoverUntil = time.Time{}
	sess.pausedForUser, sess.hostPaused = false, false
	if sess.status == "paused_for_user" {
		sess.status = "running"
		sess.message = ""
	}
}

// stopAgentSessionGuarded atomically verifies guard (when non-nil) and detaches
// the active session under sessions.mu -> App.mu so a stale control stop can
// never cancel a newer generation's session, revoke its grants, or persist
// stale state through an outgoing plugin manager after reload.
func (a *App) stopAgentSessionGuarded(pinnedMgr *plugin.Manager, driverID, name string, guard *controlResumeGuard, expectedToken uint64) error {
	key := vmKeyForDriver(driverID, name)
	var (
		sess         *agentSession
		completedEnt completedOverlayEntry
		hadCompleted bool
		ov           interface{ Remove(string) }
	)
	a.sessions.mu.Lock()
	gerr := a.withControlGuardLocked(guard, func() {
		sess = a.sessions.active[key]
		if expectedToken != 0 && (sess == nil || sess.ephemeralToken != expectedToken) {
			sess = nil
			return
		}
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
	})
	a.sessions.mu.Unlock()
	if gerr != nil {
		return gerr
	}

	if expectedToken != 0 && sess == nil {
		return nil
	}
	if sess != nil && sess.phaseToken != 0 {
		a.revokeProtectedPhase(phaseRevocation{mgr: pinnedMgr, pluginID: sess.pluginID, vmKey: key, token: sess.phaseToken, guard: guard}, "user_stopped")
	} else {
		a.revokeProtectedPhase(phaseRevocation{mgr: pinnedMgr, vmKey: key, guard: guard}, "user_stopped")
	}
	if ov != nil {
		ov.Remove(key)
	}
	a.syncTakeoverTargets()

	mgr := pinnedMgr
	if mgr == nil && guard == nil {
		mgr = a.currentPlugins().pluginMgr
	}

	restoreGuide := false
	if sess != nil {
		sess.cancel()
		if mgr != nil && a.verifyControlResumeGuard(guard) == nil {
			if sess.secretSetting != "" && !a.hasActiveAgentSession(key) {
				_ = mgr.SetSecretSetting(sess.pluginID, key, sess.secretSetting, "")
			}
			notifySession(a, mgr, guard, sess, "session/stopped", map[string]any{"reason": "user_stopped"})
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
	a.emitStateChangedScope("session")
	return nil
}

// stopAutoInstallFromControl pins a named-pipe `stop` request to the host
// generation active at entry so a concurrent reload cannot cause an old-gen
// stop request to cancel a new generation's session or call a new pluginMgr.
func (a *App) stopAutoInstallFromControl(ctx context.Context, pluginID, driverID, vmName string) error {
	guard, err := a.captureControlGuard(ctx)
	if err != nil {
		return err
	}
	if strings.TrimSpace(pluginID) == "" {
		pluginID = a.activeAgentSessionPluginID(driverID, vmName)
	}
	if err := a.stopAgentSessionGuarded(guard.mgr, driverID, vmName, guard, 0); err != nil {
		return err
	}
	if err := a.verifyControlResumeGuard(guard); err != nil {
		return err
	}
	provider, perr := a.resolveAutoInstallerProviderFrom(guard.mgr, pluginID, a.autoInstallGuestFamilyForVM(ctx, driverID, vmName))
	if perr != nil {
		return perr
	}
	vmKeyStr := vmKeyForDriver(driverID, vmName)
	secretSetting := strings.TrimSpace(provider.SecretSetting)
	if validatePluginSecretSetting(guard.mgr, provider.PluginID, secretSetting) == nil {
		if a.verifyControlResumeGuard(guard) == nil && !a.hasActiveAgentSession(vmKeyStr) {
			_ = guard.mgr.SetSecretSetting(provider.PluginID, vmKeyStr, secretSetting, "")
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
		_ = mgr.SetSecretSetting(sess.pluginID, vmKey, secretSetting, "")
	}
	a.finalizeEndedAgentSession(mgr, sess, vmKey, reason, completed)
	return true
}

type sessionOptions struct {
	request                          context.Context // bounds initialization only, never the durable session
	label, stage, policy             string
	ephemeral, autoInstall, armWatch bool
	mode, secretKey                  string
	saveUnlock                       bool
}

func (c *agentSessionController) armWatchLocked(sess *agentSession) (context.Context, uint64, context.CancelFunc) {
	previous := sess.watchCancel
	c.nextWatchID++
	sess.watchGen = c.nextWatchID
	ctx, cancel := context.WithCancel(sess.ctx)
	sess.watchCancel = cancel
	return ctx, sess.watchGen, previous
}

// Commit the session, grants and optional watcher together. Once detached, the
// old session's tokens are immutable. Never use a wildcard for delayed cleanup.
func (a *App) beginAgentSessionGuarded(mgr *plugin.Manager, pluginID string, vm driver.VMInfo, opts sessionOptions, guard *controlResumeGuard) (context.Context, uint64, bool, error) {
	request := sessionRequest(opts.request)
	key := vm.Ref().Key()
	pName := a.pluginDisplayName(mgr, pluginID)
	isAuto := opts.autoInstall || a.isAutoInstallerPlugin(mgr, pluginID)
	var previous *agentSession
	var watchCtx context.Context
	var watchGen uint64
	var prevWatchCancel context.CancelFunc

	a.sessions.mu.Lock()
	a.confirm.mu.Lock()
	a.mu.Lock()
	err := a.verifyControlResumeGuardLocked(guard)
	if err == nil {
		err = request.Err()
	}
	gen, target := a.controlGen, a.sessions.active[key]
	created := target == nil || target.pluginID != pluginID || target.controlGen != gen
	var hold string
	if err == nil && created && target != nil {
		hold = hostHold(target)
	}
	if err != nil || hold != "" {
		a.mu.Unlock()
		a.confirm.mu.Unlock()
		a.sessions.mu.Unlock()
		if hold != "" {
			err = a.computerUseHostError(hold, "err.computer_use."+hold, i18n.Vars{"name": vm.Name})
		}
		return nil, 0, false, err
	}
	if a.sessions.active == nil {
		a.sessions.active = map[string]*agentSession{}
	}
	delete(a.sessions.completedOverlays, key)
	if created {
		previous = target
		ctx, cancel := context.WithCancel(a.pluginGeneration.context())
		target = &agentSession{
			vmKey: key, driverID: vm.DriverID, vmName: vm.Name,
			pluginID: pluginID, pluginName: pName, status: "running",
			startedAt: time.Now(), controlGen: gen, ctx: ctx, cancel: cancel,
		}
		a.sessions.active[key] = target
	}
	if opts.label != "" {
		target.label = opts.label
	}
	if opts.stage != "" {
		target.stage = opts.stage
	}
	if opts.policy != "" {
		target.takeoverPolicy = opts.policy
	}
	if target.vmDir == "" {
		target.vmDir = vm.Directory
	}
	target.ephemeralGrant = target.ephemeralGrant || opts.ephemeral || opts.autoInstall
	if g, ok := a.sessions.ephemeralVMAccess[pluginID][key]; ok && g.controlGen == gen {
		target.ephemeralGrant = true
		target.ephemeralToken = g.token
	}
	if g, ok := a.confirm.protectedPhaseGrants[phaseGrantKey{pluginID, key}]; ok && !g.denied && g.controlGen == gen {
		target.phaseToken = g.token
	}
	target.isAutoInstall = target.isAutoInstall || isAuto
	if opts.autoInstall {
		target.takeoverPolicy = "lock"
		if mode := strings.ToLower(strings.TrimSpace(opts.mode)); mode != "" {
			target.autoInstallMode = mode
		}
		target.secretSetting = strings.TrimSpace(opts.secretKey)
		target.saveUnlockCredential = opts.saveUnlock
	}
	unbound := target.lastOverlayPID == 0
	if unbound && target.unboundSince.IsZero() {
		target.unboundSince = time.Now()
	}
	if opts.armWatch {
		watchCtx, watchGen, prevWatchCancel = a.sessions.armWatchLocked(target)
	}
	a.mu.Unlock()
	a.confirm.mu.Unlock()
	a.sessions.mu.Unlock()

	if prevWatchCancel != nil {
		prevWatchCancel()
	}
	if previous != nil {
		if previous.cancel != nil {
			previous.cancel()
		}
		if previous.phaseToken != 0 {
			a.revokeProtectedPhase(phaseRevocation{mgr: mgr, pluginID: previous.pluginID, vmKey: key, token: previous.phaseToken}, "session_replaced")
		}
		if previous.ephemeralToken != 0 {
			a.revokeEphemeralVMAccessGuarded(previous.pluginID, key, previous.ephemeralToken, nil)
		}
		if previous.controlGen == gen && mgr != nil && !a.hasActiveAgentSessionOwnedBy(key, previous.pluginID) {
			if previous.secretSetting != "" {
				_ = mgr.SetSecretSetting(previous.pluginID, key, previous.secretSetting, "")
			}
			notifySession(a, mgr, guard, previous, "session/stopped", map[string]any{"reason": "session_replaced"})
			if mgr.Broker() != nil {
				mgr.Broker().Audit(previous.pluginID, "SESSION_END", key+" session_replaced")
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
	a.refreshAgentSessionVisuals(key, request)
	a.syncTakeoverTargets(request)
	if unbound {
		a.wakePoll()
	}
	a.emitStateChangedScope("session")
	return watchCtx, watchGen, watchCtx != nil, request.Err()
}
