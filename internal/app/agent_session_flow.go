package app

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/host/sessionoverlay"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/plugin"
	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

type agentSession struct {
	vmKey          string
	driverID       string
	vmName         string
	pluginID       string
	pluginName     string
	label          string
	stage          string
	status         string
	message        string
	takeoverPolicy string // "auto" | "manual" | "lock"
	pausedForUser  bool
	takeoverPaused bool
	takeoverUntil  time.Time
	startedAt      time.Time
	ephemeralGrant bool

	ctx    context.Context
	cancel context.CancelFunc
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
		"host/session.begin":  a.authorizedComputerUseVMHandler(mgr, pluginID, "qmp:write", "host/session.begin", a.handleSessionBegin),
		"host/session.update": a.authorizedComputerUseVMHandler(mgr, pluginID, "qmp:write", "host/session.update", a.handleSessionUpdate),
		"host/session.end":    a.authorizedComputerUseVMHandler(mgr, pluginID, "qmp:write", "host/session.end", a.handleSessionEnd),
	}
}

func (a *App) handleSessionBegin(ctx context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	var req struct {
		VM                        string `json:"vm"`
		Label                     string `json:"label"`
		Stage                     string `json:"stage"`
		TakeoverPolicy            string `json:"takeover_policy"`
		RequestProtectedPhaseAuth bool   `json:"request_protected_phase_auth"`
		PreferUntilPhaseExit      bool   `json:"prefer_until_phase_exit"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	vm, err := a.resolveAuthorizedComputerUseVMInfo(mgr, pluginID, req.VM)
	if err != nil {
		return nil, err
	}
	if req.RequestProtectedPhaseAuth {
		phase := a.effectiveVMPhase(vm)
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
	a.beginAgentSession(mgr, pluginID, vm, strings.TrimSpace(req.Label), strings.TrimSpace(req.Stage), policy, false)
	return map[string]any{"ok": true, "vm": vm.Ref().Key()}, nil
}

func (a *App) handleSessionUpdate(_ context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	var req struct {
		VM            string `json:"vm"`
		Stage         string `json:"stage"`
		Status        string `json:"status"`
		Message       string `json:"message"`
		PausedForUser *bool  `json:"paused_for_user"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	vm, err := a.resolveAuthorizedComputerUseVMInfo(mgr, pluginID, req.VM)
	if err != nil {
		return nil, err
	}
	key := vm.Ref().Key()
	a.sessionMu.Lock()
	sess := a.agentSessions[key]
	if sess == nil || sess.pluginID != pluginID {
		a.sessionMu.Unlock()
		return nil, errors.New("no active session owned by this plugin")
	}
	if req.Stage != "" {
		sess.stage = strings.TrimSpace(req.Stage)
	}
	if req.Status != "" {
		sess.status = strings.TrimSpace(req.Status)
	}
	if req.Message != "" {
		sess.message = strings.TrimSpace(req.Message)
	}
	if req.PausedForUser != nil {
		sess.pausedForUser = *req.PausedForUser
		if !*req.PausedForUser {
			sess.takeoverPaused = false
			sess.takeoverUntil = time.Time{}
		}
	}
	a.sessionMu.Unlock()
	a.syncTakeoverTargets()
	a.refreshAgentSessionVisuals(key)
	a.emitStateChangedEvent()
	return map[string]any{"ok": true}, nil
}

func (a *App) handleSessionEnd(_ context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	var req struct {
		VM string `json:"vm"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	vm, err := a.resolveComputerUseVMInfo(req.VM)
	if err != nil {
		return nil, err
	}
	a.endAgentSession(mgr, pluginID, vm.Ref().Key(), "session_ended")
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

func (a *App) beginAgentSession(mgr *plugin.Manager, pluginID string, vm driver.VMInfo, label, stage, takeoverPolicy string, ephemeral bool) {
	key := vm.Ref().Key()
	pName := a.pluginDisplayName(mgr, pluginID)
	sctx, cancel := context.WithCancel(context.Background())

	var prevCancel context.CancelFunc
	a.sessionMu.Lock()
	if a.agentSessions == nil {
		a.agentSessions = map[string]*agentSession{}
	}
	if existing := a.agentSessions[key]; existing != nil {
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
			a.sessionMu.Unlock()
			cancel()
			a.syncTakeoverTargets()
			a.refreshAgentSessionVisuals(key)
			a.emitStateChangedEvent()
			return
		}
		prevCancel = existing.cancel
	}
	a.agentSessions[key] = &agentSession{
		vmKey:          key,
		driverID:       vm.DriverID,
		vmName:         vm.Name,
		pluginID:       pluginID,
		pluginName:     pName,
		label:          label,
		stage:          stage,
		status:         "running",
		takeoverPolicy: takeoverPolicy,
		startedAt:      time.Now(),
		ephemeralGrant: ephemeral,
		ctx:            sctx,
		cancel:         cancel,
	}
	a.sessionMu.Unlock()

	if prevCancel != nil {
		prevCancel()
	}
	// Suppress any manual text install guide while an Agent/auto-install session owns the VM.
	a.suppressInstallGuideForVM(vm.Name)
	if mgr != nil && mgr.Broker() != nil {
		mgr.Broker().Audit(pluginID, "SESSION_BEGIN", key)
	}
	a.syncTakeoverTargets()
	a.refreshAgentSessionVisuals(key)
	a.emitStateChangedEvent()
}

func (a *App) ensureAgentSessionForWrite(mgr *plugin.Manager, pluginID string, vm driver.VMInfo) {
	key := vm.Ref().Key()
	a.sessionMu.Lock()
	sess := a.agentSessions[key]
	a.sessionMu.Unlock()
	if sess != nil && sess.pluginID == pluginID {
		return
	}
	a.beginAgentSession(mgr, pluginID, vm, "", "", "auto", false)
}

func (a *App) endAgentSession(mgr *plugin.Manager, pluginID, vmKey, reason string) {
	a.sessionMu.Lock()
	sess := a.agentSessions[vmKey]
	if sess == nil || (pluginID != "" && sess.pluginID != pluginID) {
		a.sessionMu.Unlock()
		return
	}
	delete(a.agentSessions, vmKey)
	a.sessionMu.Unlock()

	sess.cancel()
	if sess.ephemeralGrant {
		a.revokeEphemeralVMAccess(sess.pluginID, vmKey)
	}
	if a.sessionOverlay != nil {
		a.sessionOverlay.Remove(vmKey)
	}
	if mgr != nil && mgr.Broker() != nil {
		mgr.Broker().Audit(sess.pluginID, "SESSION_END", vmKey+" "+reason)
	}
	a.syncTakeoverTargets()
	a.emitStateChangedEvent()
}

// StopAgentSession immediately cancels the active Agent/auto-install session on
// the VM, revokes protected-phase authorization, notifies the plugin via
// `session/stopped`, and tears down the VM-window overlay.
func (a *App) StopAgentSession(driverID, name string) error {
	key := vmKeyForDriver(driverID, name)
	a.sessionMu.Lock()
	sess := a.agentSessions[key]
	if sess != nil {
		delete(a.agentSessions, key)
	}
	a.sessionMu.Unlock()

	a.revokeProtectedPhaseForVM(key, "user_stopped")
	if a.sessionOverlay != nil {
		a.sessionOverlay.Remove(key)
	}
	a.syncTakeoverTargets()

	a.mu.Lock()
	mgr := a.pluginMgr
	a.mu.Unlock()

	if sess != nil {
		sess.cancel()
		if sess.ephemeralGrant {
			a.revokeEphemeralVMAccess(sess.pluginID, key)
		}
		if mgr != nil {
			mgr.NotifySidecar(sess.pluginID, "session/stopped", map[string]any{
				"vm":     key,
				"reason": "user_stopped",
			})
			if mgr.Broker() != nil {
				mgr.Broker().Audit(sess.pluginID, "SESSION_STOP", key)
			}
		}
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
	a.sessionMu.Lock()
	sess := a.agentSessions[key]
	if sess == nil {
		a.sessionMu.Unlock()
		return nil
	}
	sess.pausedForUser = true
	sess.status = "paused_for_user"
	sess.message = i18n.T(loc, "agent.session.paused_by_user")
	pluginID := sess.pluginID
	a.sessionMu.Unlock()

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
	key := vmKeyForDriver(driverID, name)
	a.sessionMu.Lock()
	sess := a.agentSessions[key]
	if sess == nil {
		a.sessionMu.Unlock()
		return nil
	}
	sess.takeoverPaused = false
	sess.takeoverUntil = time.Time{}
	sess.pausedForUser = false
	if sess.status == "paused_for_user" {
		sess.status = "running"
		sess.message = ""
	}
	pluginID := sess.pluginID
	a.sessionMu.Unlock()

	a.syncTakeoverTargets()
	a.mu.Lock()
	mgr := a.pluginMgr
	a.mu.Unlock()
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

func (a *App) handlePhysicalUserTakeover(vmKey, reason string) {
	now := time.Now()
	a.mu.Lock()
	pauseSec := 5
	if a.cfg != nil {
		pauseSec = a.cfg.EffectiveAgentTakeoverPauseSec()
	}
	mgr := a.pluginMgr
	a.mu.Unlock()

	a.sessionMu.Lock()
	sess := a.agentSessions[vmKey]
	if sess == nil {
		a.sessionMu.Unlock()
		return
	}
	manual := pauseSec == 0 || sess.takeoverPolicy == "manual"
	wasPaused := sess.takeoverPaused
	sess.takeoverPaused = true
	if manual {
		sess.takeoverUntil = time.Time{}
		sess.pausedForUser = true
	} else {
		sess.takeoverUntil = now.Add(time.Duration(pauseSec) * time.Second)
	}
	pluginID := sess.pluginID
	a.sessionMu.Unlock()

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
	a.sessionMu.Lock()
	sess := a.agentSessions[vmKey]
	if sess == nil {
		a.sessionMu.Unlock()
		return nil
	}
	if sess.takeoverPaused {
		if !sess.takeoverUntil.IsZero() && !now.Before(sess.takeoverUntil) {
			sess.takeoverPaused = false
			sess.takeoverUntil = time.Time{}
			a.sessionMu.Unlock()
			a.refreshAgentSessionVisuals(vmKey)
			return nil
		}
		a.sessionMu.Unlock()
		return a.computerUseHostError("user_takeover", "err.computer_use.user_takeover", i18n.Vars{"name": vmName})
	}
	if sess.pausedForUser {
		a.sessionMu.Unlock()
		return a.computerUseHostError("session_paused", "err.computer_use.session_paused", i18n.Vars{"name": vmName})
	}
	a.sessionMu.Unlock()
	return nil
}

// withSessionContext derives a call context that cancels immediately when the
// user clicks Stop on the VM's active session.
func (a *App) withSessionContext(ctx context.Context, vmKey string) (context.Context, context.CancelFunc) {
	a.sessionMu.Lock()
	sess := a.agentSessions[vmKey]
	var sctx context.Context
	if sess != nil {
		sctx = sess.ctx
	}
	a.sessionMu.Unlock()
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
	a.sessionMu.Lock()
	defer a.sessionMu.Unlock()
	return a.agentSessions[vmKey] != nil
}

func (a *App) grantEphemeralVMAccess(pluginID, vmKey string) {
	a.sessionMu.Lock()
	if a.ephemeralVMAccess == nil {
		a.ephemeralVMAccess = map[string]map[string]bool{}
	}
	if a.ephemeralVMAccess[pluginID] == nil {
		a.ephemeralVMAccess[pluginID] = map[string]bool{}
	}
	a.ephemeralVMAccess[pluginID][vmKey] = true
	a.sessionMu.Unlock()
}

func (a *App) revokeEphemeralVMAccess(pluginID, vmKey string) {
	a.sessionMu.Lock()
	if m := a.ephemeralVMAccess[pluginID]; m != nil {
		delete(m, vmKey)
		if len(m) == 0 {
			delete(a.ephemeralVMAccess, pluginID)
		}
	}
	a.sessionMu.Unlock()
}

func (a *App) hasEphemeralVMAccess(pluginID, vmKey string) bool {
	a.sessionMu.Lock()
	defer a.sessionMu.Unlock()
	return a.ephemeralVMAccess != nil && a.ephemeralVMAccess[pluginID] != nil && a.ephemeralVMAccess[pluginID][vmKey]
}

// ActiveAgentSessions returns live snapshots of all active remote-control sessions.
func (a *App) ActiveAgentSessions() []AgentSessionView {
	now := time.Now()
	a.sessionMu.Lock()
	list := make([]*agentSession, 0, len(a.agentSessions))
	for _, s := range a.agentSessions {
		if s.takeoverPaused && !s.takeoverUntil.IsZero() && !now.Before(s.takeoverUntil) {
			s.takeoverPaused = false
			s.takeoverUntil = time.Time{}
		}
		list = append(list, s)
	}
	a.sessionMu.Unlock()

	views := make([]AgentSessionView, 0, len(list))
	for _, s := range list {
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
		if grant, ok := a.lookupProtectedPhaseGrant(s.pluginID, s.vmKey); ok && grant.isActive(now) {
			v.Phase = grant.phase
			v.AuthUntilPhaseExit = grant.untilPhaseExit
			v.AuthRemainingSec = grant.remainingSeconds(now)
		}
		views = append(views, v)
	}
	sort.Slice(views, func(i, j int) bool { return views[i].VMKey < views[j].VMKey })
	return views
}

func (a *App) sessionBannerText(loc i18n.Locale, view AgentSessionView) (title, statusLine string) {
	if view.Label != "" {
		title = view.Label
	} else {
		title = i18n.M(loc, "agent.session.banner", i18n.Vars{"plugin": view.PluginName})
	}
	if view.Phase == driver.PhaseInstaller || view.Phase == driver.PhaseRecovery {
		phaseLabel := i18n.M(loc, "err.computer_use.phase."+view.Phase, nil)
		if view.AuthUntilPhaseExit {
			title = i18n.M(loc, "agent.session.phase_banner", i18n.Vars{"phase": phaseLabel})
		} else if view.AuthRemainingSec > 0 {
			mins := (view.AuthRemainingSec + 59) / 60
			title = i18n.M(loc, "agent.session.phase_banner_timer", i18n.Vars{"phase": phaseLabel, "minutes": mins})
		}
	}
	switch {
	case view.TakeoverManualWait:
		statusLine = i18n.T(loc, "agent.session.takeover_manual")
	case view.TakeoverPaused && view.TakeoverRemainSec > 0:
		statusLine = i18n.M(loc, "agent.session.takeover_countdown", i18n.Vars{"seconds": view.TakeoverRemainSec})
	case view.PausedForUser && view.Message != "":
		statusLine = view.Message
	case view.PausedForUser:
		statusLine = i18n.T(loc, "agent.session.paused_manual")
	case view.InputLocked && view.Message != "":
		statusLine = i18n.T(loc, "agent.session.locked_prefix") + view.Message
	case view.InputLocked && view.Stage != "":
		statusLine = i18n.T(loc, "agent.session.locked_prefix") + view.Stage
	case view.InputLocked:
		statusLine = i18n.T(loc, "agent.session.locked_status")
	case view.Message != "":
		statusLine = view.Message
	case view.Stage != "":
		statusLine = view.Stage
	default:
		statusLine = view.PluginName
	}
	return title, statusLine
}

func (a *App) ensureSessionOverlay() *sessionoverlay.Manager {
	a.sessionMu.Lock()
	defer a.sessionMu.Unlock()
	if a.sessionOverlay == nil && !a.sessionShuttingDown {
		a.sessionOverlay = sessionoverlay.NewManager(sessionoverlay.Callbacks{
			OnStop: func(vmKey string) {
				if ref, ok := driver.ParseVMRef(vmKey); ok {
					_ = a.StopAgentSession(ref.DriverID, ref.Name)
				} else {
					_ = a.StopAgentSession("", vmKey)
				}
			},
			OnPause: func(vmKey string) {
				if ref, ok := driver.ParseVMRef(vmKey); ok {
					_ = a.PauseAgentSession(ref.DriverID, ref.Name)
				} else {
					_ = a.PauseAgentSession("", vmKey)
				}
			},
			OnResume: func(vmKey string) {
				if ref, ok := driver.ParseVMRef(vmKey); ok {
					_ = a.ResumeAgentSession(ref.DriverID, ref.Name)
				} else {
					_ = a.ResumeAgentSession("", vmKey)
				}
			},
		})
	}
	return a.sessionOverlay
}

func (a *App) refreshAgentSessionVisuals(vmKey string) {
	a.mu.Lock()
	hasWindow := a.ctx != nil
	dark := a.themeMode != "light"
	a.mu.Unlock()
	if !hasWindow {
		return
	}
	var target *AgentSessionView
	for _, v := range a.ActiveAgentSessions() {
		if v.VMKey == vmKey {
			cp := v
			target = &cp
			break
		}
	}
	if target == nil {
		if a.sessionOverlay != nil {
			a.sessionOverlay.Remove(vmKey)
		}
		return
	}
	pid := uint32(0)
	if polled, ok := a.polledVMForDriver(target.DriverID, target.VMName); ok && polled.PID != nil && *polled.PID > 0 {
		pid = uint32(*polled.PID)
	}
	loc := a.computerUseLocale()
	title, status := a.sessionBannerText(loc, *target)
	paused := target.PausedForUser || target.TakeoverPaused
	if ov := a.ensureSessionOverlay(); ov != nil {
		ov.Upsert(sessionoverlay.State{
			VMKey:       vmKey,
			PID:         pid,
			Title:       title,
			StatusLine:  status,
			CanPause:    !paused,
			PauseLabel:  i18n.T(loc, "agent.session.pause"),
			CanResume:   paused,
			ResumeLabel: i18n.T(loc, "agent.session.resume"),
			StopLabel:   i18n.T(loc, "agent.session.stop"),
			InputLocked: target.InputLocked,
			Dark:        dark,
		})
	}
}

func (a *App) syncTakeoverTargets() {
	a.mu.Lock()
	hasWindow := a.ctx != nil
	a.mu.Unlock()
	if !hasWindow {
		return
	}
	sessions := a.ActiveAgentSessions()
	targets := make(map[uint32]host.TakeoverTarget, len(sessions))
	for _, s := range sessions {
		polled, ok := a.polledVMForDriver(s.DriverID, s.VMName)
		if !ok || polled.State != "running" || polled.PID == nil || *polled.PID <= 0 {
			continue
		}
		if s.TakeoverPolicy == "lock" {
			// Locked sessions only intercept input while actively running; pausing
			// removes the PID immediately so the user can interact freely.
			if s.InputLocked {
				targets[uint32(*polled.PID)] = host.TakeoverTarget{VMKey: s.VMKey, LockInput: true}
			}
			continue
		}
		targets[uint32(*polled.PID)] = host.TakeoverTarget{VMKey: s.VMKey, LockInput: false}
	}
	a.sessionMu.Lock()
	if a.sessionShuttingDown {
		a.sessionMu.Unlock()
		return
	}
	if a.takeoverMon == nil && len(targets) > 0 {
		a.takeoverMon = host.NewTakeoverMonitor(a.handlePhysicalUserTakeover)
	}
	mon := a.takeoverMon
	a.sessionMu.Unlock()
	if mon != nil {
		mon.SetTargetRules(targets)
	}
}

func (a *App) syncAgentSessionsOnPoll() {
	sessions := a.ActiveAgentSessions()
	if len(sessions) == 0 {
		return
	}
	a.syncTakeoverTargets()
	for _, s := range sessions {
		a.refreshAgentSessionVisuals(s.VMKey)
	}
}

func (a *App) closeAgentSessions() {
	a.sessionMu.Lock()
	a.sessionShuttingDown = true
	mon := a.takeoverMon
	a.takeoverMon = nil
	ov := a.sessionOverlay
	a.sessionOverlay = nil
	sessions := a.agentSessions
	a.agentSessions = nil
	a.ephemeralVMAccess = nil
	a.sessionMu.Unlock()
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

func (a *App) emitStateChangedEvent() {
	a.mu.Lock()
	ctx := a.ctx
	a.mu.Unlock()
	if ctx != nil {
		wailsRuntime.EventsEmit(ctx, "reims:state-changed", true)
	}
}

func (a *App) effectiveVMPhase(vm driver.VMInfo) string {
	if vm.Phase == "" {
		if pr, ok := a.driverFor(vm).(driver.PhaseReporter); ok {
			pctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if phase, err := pr.Phase(pctx, vm.Name); err == nil {
				vm.Phase = phase
			}
			cancel()
		}
	}
	return computerUseVMPhase(vm)
}
