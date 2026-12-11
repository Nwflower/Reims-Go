package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/pkg/pluginproto"
)

type completedOverlayEntry struct {
	pluginID string
	driverID string
	vmName   string
	pid      uint32
}

type agentSession struct {
	vmKey                  string
	driverID               string
	vmName                 string
	vmDir                  string
	pluginID               string
	pluginName             string
	label                  string
	stage                  string
	status                 string
	message                string
	takeoverPolicy         string // "auto" | "manual" | "lock"
	pausedForUser          bool
	hostPaused             bool
	takeoverPaused         bool
	takeoverUntil          time.Time
	startedAt              time.Time
	unboundSince           time.Time
	controlGen             uint64
	ephemeralGrant         bool
	ephemeralToken         uint64
	phaseToken             uint64
	isAutoInstall          bool
	autoInstallMode        string
	secretSetting          string
	saveUnlockCredential   bool
	finishInstallDone      bool
	sawSetupAssistant      bool
	suppressedInstallGuide bool
	lastOverlayPID         uint32
	lastPIDProbeAt         time.Time

	ctx         context.Context
	cancel      context.CancelFunc
	watchGen    uint64
	watchCancel context.CancelFunc
}

// AgentSessionView is the read-only session snapshot exposed to the frontend,
// CLI, tray menu, and Win32 VM overlay.
type AgentSessionView struct {
	VMKey              string `json:"vm_key"`
	DriverID           string `json:"driver_id"`
	VMName             string `json:"vm_name"`
	PluginID           string `json:"plugin_id"`
	PluginName         string `json:"plugin_name"`
	Label              string `json:"label,omitempty"`
	Stage              string `json:"stage,omitempty"`
	StageLabel         string `json:"stage_label,omitempty"`
	Status             string `json:"status,omitempty"`
	Message            string `json:"message,omitempty"`
	Phase              string `json:"phase,omitempty"`
	AuthUntilPhaseExit bool   `json:"auth_until_phase_exit,omitempty"`
	AuthRemainingSec   int    `json:"auth_remaining_sec,omitempty"`
	TakeoverPolicy     string `json:"takeover_policy,omitempty"`
	InputLocked        bool   `json:"input_locked,omitempty"`
	PausedForUser      bool   `json:"paused_for_user,omitempty"`
	TakeoverPaused     bool   `json:"takeover_paused,omitempty"`
	TakeoverManualWait bool   `json:"takeover_manual_wait,omitempty"`
	TakeoverRemainSec  int    `json:"takeover_remaining_sec,omitempty"`
	StartedAt          string `json:"started_at"`
}

func (a *App) sessionHostHandlers(mgr *plugin.Manager, pluginID string) map[string]plugin.RPCRequestHandler {
	if mgr == nil || mgr.Broker() == nil {
		return nil
	}
	return map[string]plugin.RPCRequestHandler{
		"host/session.begin":  a.hostAPISvc().hostVMMethod(mgr, pluginID, "host/session.begin", a.handleSessionBegin),
		"host/session.update": a.hostAPISvc().hostVMMethod(mgr, pluginID, "host/session.update", a.handleSessionUpdate),
		"host/session.end":    a.sessionEndHandler(mgr, pluginID),
	}
}

func parseVMRefFromRaw(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var req struct {
		VM string `json:"vm"`
	}
	if json.Unmarshal(raw, &req) != nil {
		return ""
	}
	return strings.TrimSpace(req.VM)
}

func (a *App) sessionEndHandler(mgr *plugin.Manager, pluginID string) plugin.RPCRequestHandler {
	authorized := a.hostAPISvc().hostVMMethod(mgr, pluginID, "host/session.end", a.handleSessionEnd)
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		if refStr := parseVMRefFromRaw(raw); refStr != "" {
			if vm, err := a.resolveComputerUseVMInfo(refStr); err == nil && a.hasActiveAgentSessionOwnedBy(vm.Ref().Key(), pluginID) {
				res, err := a.handleSessionEnd(ctx, raw, mgr, pluginID)
				if mgr.Broker() != nil {
					if err != nil {
						mgr.Broker().Audit(pluginID, "HOST_API_ERROR", "host/session.end")
					} else {
						mgr.Broker().Audit(pluginID, "HOST_API", "host/session.end")
					}
				}
				return res, err
			}
		}
		return authorized(ctx, raw)
	}
}

func (a *App) handleSessionBegin(ctx context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	guard := a.capturePluginGenGuard(mgr)
	if err := a.verifyControlResumeGuard(guard); err != nil {
		return nil, err
	}
	req, err := decodeHostParams[pluginproto.SessionBeginParams](mgr, pluginID, "host/session.begin", raw)
	if err != nil {
		return nil, err
	}
	vm, err := a.resolveAuthorizedComputerUseVMInfo(mgr, pluginID, req.VM)
	if err != nil {
		if strings.Contains(err.Error(), "not_authorized") && a.verifyControlResumeGuard(guard) == nil {
			a.abortAgentSessionForVMRef(mgr, pluginID, req.VM, "permission_denied", true)
		}
		return nil, err
	}
	if req.RequestProtectedPhaseAuth {
		phase, err := a.effectiveVMPhaseStrict(vm)
		if err != nil {
			return nil, err
		}
		if phase == driver.PhaseInstaller || phase == driver.PhaseRecovery {
			if err := a.authorizeProtectedPhase(ctx, mgr, pluginID, vm, phase, true, req.PreferUntilPhaseExit); err != nil {
				return nil, err
			}
		}
	}
	policy := strings.ToLower(strings.TrimSpace(req.TakeoverPolicy))
	if policy != "manual" && policy != "lock" {
		policy = "auto"
	}
	if err := a.beginAgentSessionGuarded(mgr, pluginID, vm, strings.TrimSpace(req.Label), strings.TrimSpace(req.Stage), policy, false, guard); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "vm": vm.Ref().Key()}, nil
}

func (a *App) handleSessionUpdate(_ context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	guard := a.capturePluginGenGuard(mgr)
	if err := a.verifyControlResumeGuard(guard); err != nil {
		return nil, err
	}
	req, err := decodeHostParams[pluginproto.SessionUpdateParams](mgr, pluginID, "host/session.update", raw)
	if err != nil {
		return nil, err
	}
	vm, err := a.resolveAuthorizedComputerUseVMInfo(mgr, pluginID, req.VM)
	if err != nil {
		return nil, err
	}
	key := vm.Ref().Key()
	a.sessions.mu.Lock()
	a.mu.Lock()
	if guard != nil {
		if gerr := a.verifyControlResumeGuardLocked(guard); gerr != nil {
			a.mu.Unlock()
			a.sessions.mu.Unlock()
			return nil, gerr
		}
	}
	sess := a.sessions.active[key]
	if sess == nil || sess.pluginID != pluginID {
		a.mu.Unlock()
		a.sessions.mu.Unlock()
		return nil, errors.New("no active session owned by this plugin")
	}
	if stg := strings.TrimSpace(req.Stage); stg != "" {
		sess.stage = stg
		if stg == "stage5_setup_assistant" {
			sess.sawSetupAssistant = true
		}
	} else if stp := strings.TrimSpace(req.Step); stp != "" {
		sess.stage = stp
		if stp == "stage5_setup_assistant" {
			sess.sawSetupAssistant = true
		}
	}
	now := time.Now()
	if sess.takeoverPaused && !sess.takeoverUntil.IsZero() && !now.Before(sess.takeoverUntil) {
		sess.takeoverPaused = false
		sess.takeoverUntil = time.Time{}
	}
	hostHeld := sess.hostPaused || sess.takeoverPaused
	if req.Status != "" {
		nextStatus := strings.TrimSpace(req.Status)
		if !hostHeld || nextStatus != "running" {
			sess.status = nextStatus
		}
	}
	if req.Message != "" {
		sess.message = strings.TrimSpace(req.Message)
	}
	if req.PausedForUser != nil {
		if *req.PausedForUser {
			sess.pausedForUser = true
		} else if !hostHeld {
			// Plugins may only clear plugin-initiated pauses; host physical
			// takeover or explicit user Pause must be resumed via ResumeAgentSession.
			sess.pausedForUser = false
		}
	}
	a.mu.Unlock()
	a.sessions.mu.Unlock()
	a.syncTakeoverTargets()
	a.refreshAgentSessionVisuals(key)
	a.emitStateChangedEvent()
	return map[string]any{"ok": true}, nil
}

func (a *App) handleSessionEnd(_ context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	guard := a.capturePluginGenGuard(mgr)
	if err := a.verifyControlResumeGuard(guard); err != nil {
		return nil, err
	}
	req, err := decodeHostParams[pluginproto.SessionEndParams](mgr, pluginID, "host/session.end", raw)
	if err != nil {
		return nil, err
	}
	vm, err := a.resolveComputerUseVMInfo(req.VM)
	if err != nil {
		return nil, err
	}
	key := vm.Ref().Key()
	a.sessions.mu.Lock()
	a.mu.Lock()
	if guard != nil {
		if gerr := a.verifyControlResumeGuardLocked(guard); gerr != nil {
			a.mu.Unlock()
			a.sessions.mu.Unlock()
			return nil, gerr
		}
	}
	sess := a.sessions.active[key]
	if sess == nil || (pluginID != "" && sess.pluginID != pluginID) {
		a.mu.Unlock()
		a.sessions.mu.Unlock()
		return map[string]any{"ok": true}, nil
	}
	if st := strings.TrimSpace(req.Status); st != "" {
		sess.status = st
	}
	if msg := strings.TrimSpace(req.Message); msg != "" {
		sess.message = msg
	}
	delete(a.sessions.active, key)
	completed := strings.EqualFold(strings.TrimSpace(sess.status), "completed")
	if sess.ephemeralGrant {
		a.deleteEphemeralVMAccessTokenLocked(sess.pluginID, key, sess.ephemeralToken)
	}
	a.mu.Unlock()
	a.sessions.mu.Unlock()
	a.finalizeEndedAgentSession(mgr, sess, key, "session_ended", completed)
	return map[string]any{"ok": true}, nil
}

func (a *App) pluginDisplayName(mgr *plugin.Manager, pluginID string) string {
	if mgr == nil || mgr.Registry() == nil {
		return pluginID
	}
	loc := a.computerUseLocale()
	if info, ok := mgr.Registry().Info(pluginID); ok {
		if name := strings.TrimSpace(info.Name.Get(string(loc))); name != "" {
			return name
		}
	}
	return pluginID
}

func (a *App) isAutoInstallerPlugin(mgr *plugin.Manager, pluginID string) bool {
	if pluginID == "" {
		return false
	}
	if mgr == nil {
		a.mu.Lock()
		mgr = a.pluginMgr
		a.mu.Unlock()
	}
	if mgr == nil || mgr.Registry() == nil {
		return false
	}
	for _, item := range mgr.Registry().AutoInstallersForFamily("") {
		if item.PluginID == pluginID {
			return true
		}
	}
	return false
}

func (a *App) hasActiveAgentSessionOwnedBy(vmKey, pluginID string) bool {
	a.sessions.mu.Lock()
	defer a.sessions.mu.Unlock()
	sess := a.sessions.active[vmKey]
	return sess != nil && (pluginID == "" || sess.pluginID == pluginID)
}

func (a *App) startAutoInstallSessionWatchGuarded(vmKey, pluginID string, guard *controlResumeGuard) (context.Context, uint64, bool) {
	var prevCancel context.CancelFunc
	a.sessions.mu.Lock()
	if guard != nil {
		a.mu.Lock()
		if a.verifyControlResumeGuardLocked(guard) != nil {
			a.mu.Unlock()
			a.sessions.mu.Unlock()
			return nil, 0, false
		}
		sess := a.sessions.active[vmKey]
		if sess == nil || (pluginID != "" && sess.pluginID != pluginID) {
			a.mu.Unlock()
			a.sessions.mu.Unlock()
			return nil, 0, false
		}
		prevCancel = sess.watchCancel
		a.sessions.nextWatchID++
		gen := a.sessions.nextWatchID
		sess.watchGen = gen
		wctx, wcancel := context.WithCancel(sess.ctx)
		sess.watchCancel = wcancel
		a.mu.Unlock()
		a.sessions.mu.Unlock()
		if prevCancel != nil {
			prevCancel()
		}
		return wctx, gen, true
	}
	sess := a.sessions.active[vmKey]
	if sess == nil || (pluginID != "" && sess.pluginID != pluginID) {
		a.sessions.mu.Unlock()
		return nil, 0, false
	}
	prevCancel = sess.watchCancel
	a.sessions.nextWatchID++
	gen := a.sessions.nextWatchID
	sess.watchGen = gen
	wctx, wcancel := context.WithCancel(sess.ctx)
	sess.watchCancel = wcancel
	a.sessions.mu.Unlock()
	if prevCancel != nil {
		prevCancel()
	}
	return wctx, gen, true
}

func (a *App) isCurrentAutoInstallSessionWatch(vmKey, pluginID string, gen uint64) bool {
	a.sessions.mu.Lock()
	defer a.sessions.mu.Unlock()
	sess := a.sessions.active[vmKey]
	return sess != nil && (pluginID == "" || sess.pluginID == pluginID) && sess.watchGen == gen
}

func (a *App) markAgentSessionFinishInstallDone(vmKey string) {
	if vmKey == "" {
		return
	}
	a.sessions.mu.Lock()
	if sess := a.sessions.active[vmKey]; sess != nil {
		sess.finishInstallDone = true
	}
	a.sessions.mu.Unlock()
}

func (a *App) beginAgentSessionGuarded(mgr *plugin.Manager, pluginID string, vm driver.VMInfo, label, stage, takeoverPolicy string, ephemeral bool, guard *controlResumeGuard) error {
	key := vm.Ref().Key()
	pName := a.pluginDisplayName(mgr, pluginID)
	isAuto := a.isAutoInstallerPlugin(mgr, pluginID)

	type replacedSessionSnapshot struct {
		pluginID       string
		vmKey          string
		watchCancel    context.CancelFunc
		cancel         context.CancelFunc
		ephemeralGrant bool
		secretSetting  string
	}
	var (
		prevSnap *replacedSessionSnapshot
		target   *agentSession
		updated  bool
		unbound  bool
	)
	a.sessions.mu.Lock()
	a.confirm.mu.Lock()
	a.mu.Lock()
	if guard != nil {
		if gerr := a.verifyControlResumeGuardLocked(guard); gerr != nil {
			a.mu.Unlock()
			a.confirm.mu.Unlock()
			a.sessions.mu.Unlock()
			return gerr
		}
	}
	curGen := a.shell.controlGen
	var ephemeralToken uint64
	if a.sessions.ephemeralVMAccess != nil {
		if g, ok := a.sessions.ephemeralVMAccess[pluginID][key]; ok && g.controlGen == curGen {
			ephemeral = true
			ephemeralToken = g.token
		}
	}
	var phaseToken uint64
	if g, ok := a.confirm.protectedPhaseGrants[phaseGrantKey{pluginID: pluginID, vmKey: key}]; ok && !g.denied && g.controlGen == curGen {
		phaseToken = g.token
	}
	if a.sessions.active == nil {
		a.sessions.active = map[string]*agentSession{}
	}
	delete(a.sessions.completedOverlays, key)
	if existing := a.sessions.active[key]; existing != nil {
		if existing.pluginID == pluginID {
			if label != "" {
				existing.label = label
			}
			if stage != "" {
				existing.stage = stage
			}
			if takeoverPolicy != "" {
				existing.takeoverPolicy = takeoverPolicy
			}
			if ephemeral {
				existing.ephemeralGrant = true
			}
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
			if isAuto {
				existing.isAutoInstall = true
			}
			unbound = existing.lastOverlayPID == 0
			if unbound && existing.unboundSince.IsZero() {
				existing.unboundSince = time.Now()
			}
			target = existing
			updated = true
		} else {
			prevSnap = &replacedSessionSnapshot{
				pluginID:       existing.pluginID,
				vmKey:          existing.vmKey,
				watchCancel:    existing.watchCancel,
				cancel:         existing.cancel,
				ephemeralGrant: existing.ephemeralGrant,
				secretSetting:  existing.secretSetting,
			}
		}
	}
	if !updated {
		sctx, cancel := context.WithCancel(context.Background())
		now := time.Now()
		sess := &agentSession{
			vmKey:          key,
			driverID:       vm.DriverID,
			vmName:         vm.Name,
			vmDir:          vm.Directory,
			pluginID:       pluginID,
			pluginName:     pName,
			label:          label,
			stage:          stage,
			status:         "running",
			takeoverPolicy: takeoverPolicy,
			startedAt:      now,
			unboundSince:   now,
			controlGen:     curGen,
			ephemeralGrant: ephemeral,
			ephemeralToken: ephemeralToken,
			phaseToken:     phaseToken,
			isAutoInstall:  isAuto,
			ctx:            sctx,
			cancel:         cancel,
		}
		a.sessions.active[key] = sess
		target = sess
	}
	a.mu.Unlock()
	a.confirm.mu.Unlock()
	a.sessions.mu.Unlock()

	if updated {
		if a.suppressInstallGuideForVM(vm.Name) {
			a.sessions.mu.Lock()
			if cur := a.sessions.active[key]; cur == target {
				cur.suppressedInstallGuide = true
			}
			a.sessions.mu.Unlock()
		}
		a.markInstallGuideRecheck(vm.Name)
		a.refreshAgentSessionVisuals(key)
		a.syncTakeoverTargets()
		if unbound {
			a.wakePoll()
		}
		a.emitStateChangedEvent()
		return nil
	}
	sess := target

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
	// Suppress any manual text install guide while an Agent/auto-install session owns the VM.
	if a.suppressInstallGuideForVM(vm.Name) {
		a.sessions.mu.Lock()
		if cur := a.sessions.active[key]; cur == sess {
			cur.suppressedInstallGuide = true
		}
		a.sessions.mu.Unlock()
	}
	a.markInstallGuideRecheck(vm.Name)
	if mgr != nil && mgr.Broker() != nil {
		mgr.Broker().Audit(pluginID, "SESSION_BEGIN", key)
	}
	a.refreshAgentSessionVisuals(key)
	a.syncTakeoverTargets()
	a.wakePoll()
	a.emitStateChangedEvent()
	return nil
}

func (a *App) ensureAgentSessionForWrite(mgr *plugin.Manager, pluginID string, vm driver.VMInfo) {
	guard := a.capturePluginGenGuard(mgr)
	key := vm.Ref().Key()
	a.sessions.mu.Lock()
	sess := a.sessions.active[key]
	a.sessions.mu.Unlock()
	if sess != nil && sess.pluginID == pluginID {
		return
	}
	_ = a.beginAgentSessionGuarded(mgr, pluginID, vm, "", "", "auto", false, guard)
}

func (a *App) hasActiveAgentSessions() bool {
	a.sessions.mu.Lock()
	defer a.sessions.mu.Unlock()
	return len(a.sessions.active) > 0
}

// withSessionContext derives a call context that cancels immediately when the
// user clicks Stop on the VM's active session.
func (a *App) withSessionContext(ctx context.Context, vmKey string) (context.Context, context.CancelFunc) {
	a.sessions.mu.Lock()
	sess := a.sessions.active[vmKey]
	var sctx context.Context
	if sess != nil {
		sctx = sess.ctx
	}
	a.sessions.mu.Unlock()
	if sctx == nil {
		return ctx, func() {}
	}
	derived, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(sctx, cancel)
	return derived, func() {
		stop()
		cancel()
	}
}

func (a *App) hasActiveAgentSession(vmKey string) bool {
	a.sessions.mu.Lock()
	defer a.sessions.mu.Unlock()
	return a.sessions.active[vmKey] != nil
}

func (a *App) revokeEphemeralVMAccess(pluginID, vmKey string) {
	a.sessions.mu.Lock()
	a.deleteEphemeralVMAccessTokenLocked(pluginID, vmKey, 0)
	a.sessions.mu.Unlock()
}

func (a *App) hasEphemeralVMAccess(pluginID, vmKey string) bool {
	a.sessions.mu.Lock()
	defer a.sessions.mu.Unlock()
	m := a.sessions.ephemeralVMAccess[pluginID]
	if m == nil {
		return false
	}
	g, ok := m[vmKey]
	if !ok {
		return false
	}
	a.mu.Lock()
	curGen := a.shell.controlGen
	a.mu.Unlock()
	if g.controlGen != curGen {
		delete(m, vmKey)
		if len(m) == 0 {
			delete(a.sessions.ephemeralVMAccess, pluginID)
		}
		return false
	}
	return true
}

// syncAutoInstallSessionProgress mirrors stage/message updates returned by
// autoinstall/status into the live Agent session so the VM overlay always
// reflects the latest step even if the plugin did not emit a separate push.
func (a *App) syncAutoInstallSessionProgress(vmKey, pluginID, stage, message string) {
	a.syncAutoInstallSessionProgressForWatch(vmKey, pluginID, 0, stage, message)
}

// syncAutoInstallSessionProgressForWatch atomically verifies watchID (when
// non-zero) and updates stage/message inside the same sessions.mu critical
// section so a stale watcher can never overwrite a replacement session.
func (a *App) syncAutoInstallSessionProgressForWatch(vmKey, pluginID string, watchID uint64, stage, message string) bool {
	stage = strings.TrimSpace(stage)
	message = strings.TrimSpace(message)
	if vmKey == "" || (stage == "" && message == "") {
		return false
	}
	matched := false
	changed := false
	a.sessions.mu.Lock()
	sess := a.sessions.active[vmKey]
	if sess != nil && (pluginID == "" || sess.pluginID == pluginID) && (watchID == 0 || sess.watchGen == watchID) {
		matched = true
		if sess.isAutoInstall && sess.autoInstallMode == "recovery_only" && stage == "stage5_setup_assistant" {
			stage = "stage5_wait_reboot"
		}
		if stage != "" && sess.stage != stage {
			sess.stage = stage
			changed = true
		}
		if message != "" && !sess.pausedForUser && !sess.takeoverPaused && sess.message != message {
			sess.message = message
			changed = true
		}
	}
	a.sessions.mu.Unlock()
	if changed {
		a.refreshAgentSessionVisuals(vmKey)
	}
	return matched
}

func (a *App) emitStateChangedEvent() {
	a.emitStateChanged()
}

func (a *App) effectiveVMPhase(vm driver.VMInfo) string {
	phase, err := a.effectiveVMPhaseStrict(vm)
	if err != nil {
		return computerUseVMPhase(vm)
	}
	return phase
}

// effectiveVMPhaseStrict resolves the VM's phase and fails closed when a
// PhaseReporter driver returns an error, except when an older sidecar driver
// reports RPCMethodNotFound (no `driver/phase` method), which is treated as no
// protected phase for backwards compatibility.
func (a *App) effectiveVMPhaseStrict(vm driver.VMInfo) (string, error) {
	if vm.Phase == "" {
		if pr, ok := a.driverFor(vm).(driver.PhaseReporter); ok {
			pctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			phase, err := pr.Phase(pctx, vm.Name)
			cancel()
			if err != nil {
				var rpcErr *plugin.RPCError
				if errors.As(err, &rpcErr) && rpcErr.Code == plugin.RPCMethodNotFound {
					return computerUseVMPhase(vm), nil
				}
				return "", err
			}
			vm.Phase = phase
		}
	}
	// A Stambha boot volume or RAW image can start both Recovery and an installed
	// system. Its presence alone cannot establish that automation is safe.
	if vm.DriverID == driver.BuiltinStambhaDriverID && vm.Phase == "" {
		return "", errors.New("Stambha does not report the guest installation phase")
	}
	return computerUseVMPhase(vm), nil
}
