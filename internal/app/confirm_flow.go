package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/control"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/plugin"
	vmsvc "github.com/Nwflower/reims-go/internal/service/vm"
	"github.com/Nwflower/reims-go/internal/uihost"
	"github.com/Nwflower/reims-go/pkg/pluginproto"
)

var (
	confirmPromptTimeout         = 2 * time.Minute
	protectedPhaseDenialCooldown = 30 * time.Second
)

// ConfirmResolvedEvent notifies the desktop window when a pending confirmation
// prompt closes (answered, timed out, or canceled) so stale modals never linger.
type ConfirmResolvedEvent struct {
	ID     string `json:"id"`
	Reason string `json:"reason,omitempty"`
}

// ConfirmPrompt describes a host-native confirmation dialog shown for
// `host/ui.confirm`, #105 protected-phase authorization, or custom download mirrors.
type ConfirmPrompt struct {
	ID                   string `json:"id"`
	Kind                 string `json:"kind"` // "generic" | "protected_phase" | "custom_mirror"
	PluginID             string `json:"plugin_id"`
	PluginName           string `json:"plugin_name"`
	Publisher            string `json:"publisher,omitempty"`
	Trust                string `json:"trust,omitempty"`
	VM                   string `json:"vm,omitempty"`
	VMName               string `json:"vm_name,omitempty"`
	Phase                string `json:"phase,omitempty"`
	Title                string `json:"title"`
	Message              string `json:"message"`
	ConfirmLabel         string `json:"confirm_label,omitempty"`
	CancelLabel          string `json:"cancel_label,omitempty"`
	Danger               bool   `json:"danger,omitempty"`
	AllowDurationChoice  bool   `json:"allow_duration_choice,omitempty"`
	DefaultDurationMin   int    `json:"default_duration_minutes,omitempty"`
	PreferUntilPhaseExit bool   `json:"prefer_until_phase_exit,omitempty"`
	Origin               string `json:"origin,omitempty"`
}

// ConfirmResolution carries the user's answer from the desktop confirmation dialog.
type ConfirmResolution struct {
	uiGen           uint64
	Approved        bool   `json:"approved"`
	DurationMinutes int    `json:"duration_minutes,omitempty"`
	UntilPhaseExit  bool   `json:"until_phase_exit,omitempty"`
	Reason          string `json:"reason,omitempty"`
}

func (g protectedPhaseGrant) remainingSeconds(now time.Time) int {
	if !g.isActive(now) || g.untilPhaseExit {
		return 0
	}
	rem := int(time.Until(g.expiresAt).Seconds())
	if rem < 0 {
		return 0
	}
	return rem
}

func (a *App) confirmHostHandlers(mgr *plugin.Manager, pluginID string) map[string]plugin.RPCRequestHandler {
	if mgr == nil || mgr.Broker() == nil {
		return nil
	}
	broker := mgr.Broker()
	return map[string]plugin.RPCRequestHandler{
		"host/ui.confirm": a.hostAPISvc().hostMethod(mgr, pluginID, "host/ui.confirm", func(ctx context.Context, raw json.RawMessage) (any, error) {
			req, err := decodeHostParams[pluginproto.ConfirmParams](mgr, pluginID, "host/ui.confirm", raw)
			if err != nil {
				return nil, err
			}
			if strings.TrimSpace(req.Title) == "" && strings.TrimSpace(req.Message) == "" {
				return nil, errors.New("title or message is required")
			}
			kind := "generic"
			var vmKeyStr, vmName string
			if strings.TrimSpace(req.VM) != "" {
				if info, err := a.resolveComputerUseVMInfo(req.VM); err == nil {
					vmKeyStr = info.Ref().Key()
					vmName = info.Name
				} else {
					vmKeyStr = strings.TrimSpace(req.VM)
					vmName = vmNameFromKey(vmKeyStr)
				}
			}
			phase := strings.TrimSpace(req.ProtectedPhase)
			var prompt ConfirmPrompt
			if phase == driver.PhaseInstaller || phase == driver.PhaseRecovery {
				if strings.TrimSpace(req.VM) == "" {
					return nil, errors.New("vm is required for protected_phase confirmation")
				}
				vmInfo, err := a.resolveComputerUseVMInfo(req.VM)
				if err != nil {
					return nil, err
				}
				kind = "protected_phase"
				vmKeyStr = vmInfo.Ref().Key()
				vmName = vmInfo.Name
				// Never allow plugins to spoof the #105 protected-phase dialog title,
				// message, button labels, or danger flag; always render the host's
				// canonical warning prompt.
				prompt = a.buildProtectedPhasePrompt(pluginID, vmInfo, phase, req.PreferUntilPhaseExit)
				if req.DefaultDurationMin > 0 {
					prompt.DefaultDurationMin = req.DefaultDurationMin
				}
			} else {
				prompt = ConfirmPrompt{
					Kind:                 kind,
					VM:                   vmKeyStr,
					VMName:               vmName,
					Phase:                phase,
					Title:                strings.TrimSpace(req.Title),
					Message:              strings.TrimSpace(req.Message),
					ConfirmLabel:         strings.TrimSpace(req.ConfirmLabel),
					CancelLabel:          strings.TrimSpace(req.CancelLabel),
					Danger:               req.Danger,
					AllowDurationChoice:  req.AllowDurationChoice,
					DefaultDurationMin:   req.DefaultDurationMin,
					PreferUntilPhaseExit: req.PreferUntilPhaseExit,
				}
			}
			guard := a.capturePluginGenGuard(mgr)
			var tok uint64
			if kind == "protected_phase" {
				key := phaseGrantKey{pluginID: pluginID, vmKey: vmKeyStr}
				tok, err = reservePhasePrompt(a, key, guard, true)
				if err != nil {
					return nil, err
				}
				defer a.confirm.releasePrompt(key, tok)
			}
			res, err := a.requestHostConfirmGuarded(ctx, broker, mgr.Registry(), pluginID, prompt, guard)
			if err != nil {
				if kind == "protected_phase" && vmKeyStr != "" {
					a.handlePluginPermissionDeniedForVMGuarded(mgr, pluginID, vmKeyStr, vmName, "confirmation_denied", guard, tok)
				}
				return nil, err
			}
			if kind == "protected_phase" && vmKeyStr != "" {
				if res.Approved {
					if _, err := a.grantProtectedPhaseForUI(mgr, pluginID, vmKeyStr, phase, res.DurationMinutes, res.UntilPhaseExit, guard, res.uiGen, tok); err != nil {
						if errors.Is(err, uihost.ErrDetached) {
							return nil, err
						}
						return pluginproto.ConfirmResult{Approved: false, Reason: "reloading"}, nil
					}
				} else {
					a.recordProtectedPhaseDenialGuarded(mgr, broker, pluginID, vmKeyStr, vmName, phase, guard, tok)
				}
			}
			return pluginproto.ConfirmResult{
				Approved:        res.Approved,
				DurationMinutes: res.DurationMinutes,
				UntilPhaseExit:  res.UntilPhaseExit,
				Reason:          res.Reason,
			}, nil
		}),
	}
}

func (a *App) requestHostConfirm(ctx context.Context, broker *plugin.Broker, reg *plugin.Registry, pluginID string, prompt ConfirmPrompt) (ConfirmResolution, error) {
	return a.requestHostConfirmGuarded(ctx, broker, reg, pluginID, prompt, nil)
}

func (a *App) requestHostConfirmGuarded(ctx context.Context, broker *plugin.Broker, reg *plugin.Registry, pluginID string, prompt ConfirmPrompt, guard *controlResumeGuard) (ConfirmResolution, error) {
	a.mu.Lock()
	if err := a.verifyControlResumeGuardLocked(guard); err != nil {
		a.mu.Unlock()
		return ConfirmResolution{}, err
	}
	emit := a.confirm.emit
	dismiss := a.confirm.dismiss
	ui := a.ui.Current()
	if guard != nil {
		guard.uiGen = ui.Generation()
	}
	locale := i18n.EffectiveLocale(i18n.Auto)
	if a.cfg != nil {
		locale = i18n.EffectiveLocale(a.cfg.Locale)
	}
	a.mu.Unlock()
	if !ui.IsAlive() && (emit == nil || ui != nil) {
		return ConfirmResolution{}, fmt.Errorf("confirmation_unavailable: %w", uihost.ErrDetached)
	}

	prompt.PluginID = pluginID
	if prompt.PluginName == "" {
		prompt.PluginName = pluginID
	}
	if reg != nil {
		if info, found := reg.AuthSnapshot(pluginID); found {
			if name := strings.TrimSpace(info.Name.Get(string(locale))); name != "" {
				prompt.PluginName = name
			}
			prompt.Publisher = info.Publisher
			prompt.Trust = string(info.Trust)
		}
	}

	ch := make(chan ConfirmResolution, 1)
	a.confirm.dispatchMu.Lock()
	a.confirm.mu.Lock()
	if err := a.ui.Commit(ui.Generation(), nil); err != nil {
		a.confirm.mu.Unlock()
		a.confirm.dispatchMu.Unlock()
		return ConfirmResolution{}, err
	}
	gerr := a.withControlGuardLocked(guard, func() {
		if a.confirm.pending == nil {
			a.confirm.pending = map[string]chan ConfirmResolution{}
		}
		a.confirm.seq++
		prompt.ID = ui.PromptID("confirm", a.confirm.seq)
		a.confirm.pending[prompt.ID] = ch
	})
	a.confirm.mu.Unlock()
	if gerr != nil {
		a.confirm.dispatchMu.Unlock()
		return ConfirmResolution{}, gerr
	}

	if emit != nil {
		emit(prompt)
	} else {
		showWindow(a, ui)
		emitUI(ui, "reims:confirm-request", prompt)
	}
	a.confirm.dispatchMu.Unlock()

	dismissed := false
	clearPrompt := func(reason string) {
		a.confirm.mu.Lock()
		delete(a.confirm.pending, prompt.ID)
		a.confirm.mu.Unlock()
		if dismissed {
			return
		}
		dismissed = true
		if dismiss != nil {
			dismiss(prompt.ID, reason)
		} else if emit == nil {
			emitUI(ui, "reims:confirm-resolved", ConfirmResolvedEvent{ID: prompt.ID, Reason: reason})
		}
	}
	defer clearPrompt("canceled")

	timer := time.NewTimer(confirmPromptTimeout)
	defer timer.Stop()
	select {
	case <-ui.Done():
		return ConfirmResolution{}, uihost.ErrDetached
	case res, open := <-ch:
		if err := a.ui.Commit(ui.Generation(), nil); err != nil {
			return ConfirmResolution{}, err
		}
		if !open {
			clearPrompt("canceled")
			return ConfirmResolution{Approved: false, Reason: "canceled"}, nil
		}
		reason := res.Reason
		if reason == "" {
			if res.Approved {
				reason = "approved"
			} else {
				reason = "denied"
			}
		}
		clearPrompt(reason)
		if err := a.ui.Commit(ui.Generation(), func() { res.uiGen = ui.Generation() }); err != nil {
			return ConfirmResolution{}, err
		}
		return res, nil
	case <-ctx.Done():
		if ui != nil && !ui.IsAlive() {
			return ConfirmResolution{}, uihost.ErrDetached
		}
		clearPrompt("canceled")
		return ConfirmResolution{Approved: false, Reason: "canceled"}, ctx.Err()
	case <-timer.C:
		clearPrompt("timeout")
		if broker != nil {
			broker.Audit(pluginID, "CONFIRM_TIMEOUT", prompt.Kind)
		}
		return ConfirmResolution{Approved: false, Reason: "timeout"}, nil
	}
}

// ResolveConfirmRequest delivers the user's answer to a pending host confirmation dialog.
func (a *App) ResolveConfirmRequest(id string, approved bool, durationMinutes int, untilPhaseExit bool) error {
	if approved && !untilPhaseExit && durationMinutes <= 0 {
		durationMinutes = 30
	}
	a.confirm.mu.Lock()
	defer a.confirm.mu.Unlock()
	ch, ok := a.confirm.pending[id]
	if !ok {
		if err := a.ui.Reply(id, nil); err != nil {
			return err
		}
		return errors.New("confirmation request has expired or was already resolved")
	}
	return a.ui.Reply(id, func() {
		delete(a.confirm.pending, id)
		ch <- ConfirmResolution{Approved: approved, DurationMinutes: durationMinutes, UntilPhaseExit: untilPhaseExit}
	})
}

func (c *confirmController) invalidate() map[string]chan ConfirmResolution {
	c.mu.Lock()
	pending := c.pending
	c.pending = nil
	c.protectedPhaseGrants = nil
	c.protectedPhaseInFlight = nil
	c.mu.Unlock()
	for _, ch := range pending {
		close(ch)
	}
	return pending
}

func (a *App) cancelPendingConfirmations() {
	a.confirm.dispatchMu.Lock()
	defer a.confirm.dispatchMu.Unlock()
	pending := a.confirm.invalidate()
	a.mu.Lock()
	emit := a.confirm.emit
	dismiss := a.confirm.dismiss
	a.mu.Unlock()
	for id := range pending {
		if dismiss != nil {
			dismiss(id, "canceled")
		} else if emit == nil {
			a.emit("reims:confirm-resolved", ConfirmResolvedEvent{ID: id, Reason: "canceled"})
		}
	}
}

func normalizeGrantDuration(minutes int) time.Duration {
	switch minutes {
	case 10, 30, 60:
		return time.Duration(minutes) * time.Minute
	default:
		if minutes <= 0 {
			return 30 * time.Minute
		}
		if minutes > 120 {
			return 120 * time.Minute
		}
		return time.Duration(minutes) * time.Minute
	}
}

func (a *App) lookupProtectedPhaseGrant(pluginID, vmKey string) (protectedPhaseGrant, bool) {
	now := time.Now()
	key := phaseGrantKey{pluginID: pluginID, vmKey: vmKey}
	a.confirm.mu.Lock()
	defer a.confirm.mu.Unlock()
	a.mu.Lock()
	curGen := a.controlGen
	a.mu.Unlock()
	g, ok := a.confirm.protectedPhaseGrants[key]
	if !ok {
		return protectedPhaseGrant{}, false
	}
	if g.controlGen != curGen || (!g.denied && a.ui.Commit(g.uiGen, nil) != nil) {
		delete(a.confirm.protectedPhaseGrants, key)
		return protectedPhaseGrant{}, false
	}
	if g.denied && !g.isDeniedActive(now) {
		delete(a.confirm.protectedPhaseGrants, key)
		return protectedPhaseGrant{}, false
	}
	if !g.denied && !g.isActive(now) {
		delete(a.confirm.protectedPhaseGrants, key)
		return protectedPhaseGrant{pluginID: pluginID, vmKey: vmKey, phase: g.phase, expiresAt: g.expiresAt}, false
	}
	return g, true
}

func (a *App) buildProtectedPhasePrompt(pluginID string, vm driver.VMInfo, phase string, preferUntilExit bool) ConfirmPrompt {
	loc := a.computerUseLocale()
	phaseLabel := i18n.M(loc, "err.computer_use.phase."+phase, nil)
	return ConfirmPrompt{
		Kind:                 "protected_phase",
		PluginID:             pluginID,
		VM:                   vm.Ref().Key(),
		VMName:               vm.Name,
		Phase:                phase,
		Title:                i18n.M(loc, "confirm.phase.title", i18n.Vars{"phase": phaseLabel}),
		Message:              i18n.M(loc, "confirm.phase.message", i18n.Vars{"name": vm.Name, "phase": phaseLabel}),
		ConfirmLabel:         i18n.T(loc, "confirm.phase.allow"),
		CancelLabel:          i18n.T(loc, "confirm.phase.deny"),
		Danger:               true,
		AllowDurationChoice:  true,
		DefaultDurationMin:   30,
		PreferUntilPhaseExit: preferUntilExit,
	}
}

// authorizeProtectedPhase enforces #105 for `installer` and `recovery` phases.
// When blocking is false (ordinary host/console.* calls), an unauthorized call
// triggers a native confirmation dialog asynchronously and returns
// `confirmation_required` immediately. When blocking is true (explicit
// host/session.begin requesting protected-phase auth), it waits for the user's
// decision and returns nil or `confirmation_denied`.
func (a *App) authorizeProtectedPhase(ctx context.Context, mgr *plugin.Manager, pluginID string, vm driver.VMInfo, phase string, blocking, preferUntilExit bool) error {
	if phase != driver.PhaseInstaller && phase != driver.PhaseRecovery {
		return nil
	}
	vmKeyStr := vm.Ref().Key()
	var broker *plugin.Broker
	var reg *plugin.Registry
	if mgr != nil {
		broker = mgr.Broker()
		reg = mgr.Registry()
	}

	guard := a.capturePluginGenGuard(mgr)
	now := time.Now()
	key := phaseGrantKey{pluginID: pluginID, vmKey: vmKeyStr}
	a.confirm.mu.Lock()
	a.mu.Lock()
	curGen := a.controlGen
	a.mu.Unlock()
	g, exists := a.confirm.protectedPhaseGrants[key]
	if exists && g.controlGen != curGen {
		delete(a.confirm.protectedPhaseGrants, key)
		exists = false
	} else if exists && g.denied && !g.isDeniedActive(now) {
		delete(a.confirm.protectedPhaseGrants, key)
		exists = false
	} else if exists && !g.denied && !g.isActive(now) {
		delete(a.confirm.protectedPhaseGrants, key)
		exists = false
		if broker != nil {
			broker.Audit(pluginID, "PHASE_AUTH_EXPIRED", vmKeyStr+" "+g.phase)
		}
	}
	if exists && g.isActive(now) && g.phase == phase {
		// Cancellation may already be visible while the disconnect callback
		// is waiting for confirm.mu. Check the issuing UI at the point of use.
		err := a.ui.Commit(g.uiGen, nil)
		if err != nil {
			delete(a.confirm.protectedPhaseGrants, key)
		}
		a.confirm.mu.Unlock()
		return err
	}
	a.confirm.mu.Unlock()
	if exists && g.denied && !blocking {
		if a.hasActiveAgentSessionOwnedBy(vmKeyStr, pluginID) {
			a.handlePluginPermissionDeniedForVMGuarded(mgr, pluginID, vmKeyStr, vm.Name, "confirmation_denied", guard, 0)
		}
		return a.computerUseHostError("confirmation_denied", "err.computer_use.phase_denied", i18n.Vars{"name": vm.Name})
	}

	prompt := a.buildProtectedPhasePrompt(pluginID, vm, phase, preferUntilExit)
	tok, err := reservePhasePrompt(a, key, guard, blocking)
	if err != nil {
		return err
	}
	decide := func(ctx context.Context) error {
		defer a.confirm.releasePrompt(key, tok)
		res, err := a.requestHostConfirmGuarded(ctx, broker, reg, pluginID, prompt, guard)
		if err != nil {
			if blocking || (!errors.Is(err, control.ErrHostNotReady) && !errors.Is(err, control.ErrHostShuttingDown)) {
				a.handlePluginPermissionDeniedForVMGuarded(mgr, pluginID, vmKeyStr, vm.Name, "confirmation_denied", guard, tok)
			}
			return err
		}
		if res.Approved {
			_, err = a.grantProtectedPhaseForUI(mgr, pluginID, vmKeyStr, phase, res.DurationMinutes, res.UntilPhaseExit, guard, res.uiGen, tok)
			if err == nil || errors.Is(err, uihost.ErrDetached) {
				return err
			}
		} else {
			a.recordProtectedPhaseDenialGuarded(mgr, broker, pluginID, vmKeyStr, vm.Name, phase, guard, tok)
		}
		return a.computerUseHostError("confirmation_denied", "err.computer_use.phase_denied", i18n.Vars{"name": vm.Name})
	}
	if blocking {
		return decide(ctx)
	}
	if tok != 0 {
		go decide(context.Background())
	}

	phaseLabel := i18n.M(a.computerUseLocale(), "err.computer_use.phase."+phase, nil)
	return a.computerUseHostError("confirmation_required", "err.computer_use.phase_confirmation", i18n.Vars{"name": vm.Name, "phase": phaseLabel})
}

// Only revoke authorizations that existed when the shared scan began.
func (a *App) reconcilePhases(scan vmsvc.Scan) {
	a.confirm.mu.Lock()
	a.mu.Lock()
	if scan.Key != inventoryKeyLocked(a) || scan.Order < max(a.vm.observed.Order, a.vm.preview.Order) {
		a.mu.Unlock()
		a.confirm.mu.Unlock()
		return
	}
	mgr, transitions := a.pluginMgr, maps.Clone(a.vm.transitions)
	a.mu.Unlock()
	changes := vmsvc.ComparePhases(scan.Rows, a.confirm.lastVMPhases, transitions)
	a.confirm.lastVMPhases = changes.Current
	var revoked []phaseGrantKey
	for k, g := range a.confirm.protectedPhaseGrants {
		if !g.denied && g.token <= scan.Grants && changes.RevokeReason(k.vmKey) != "" {
			delete(a.confirm.protectedPhaseGrants, k)
			revoked = append(revoked, k)
		}
	}
	for k, id := range a.confirm.protectedPhaseInFlight {
		if id <= scan.Prompts && changes.RevokeReason(k.vmKey) != "" {
			delete(a.confirm.protectedPhaseInFlight, k)
		}
	}
	a.confirm.mu.Unlock()
	if mgr == nil {
		return
	}
	if broker := mgr.Broker(); broker != nil {
		for _, k := range revoked {
			broker.Audit(k.pluginID, "PHASE_AUTH_REVOKED", k.vmKey+" "+changes.RevokeReason(k.vmKey))
		}
	}
	for _, event := range changes.Events {
		mgr.NotifyRunningSidecars("vm/phaseChanged", event)
	}
}

// An explicit prompt supersedes any earlier dialog for the same plugin and VM.
// Background callers share a pending prompt. The token must still match at commit.
func reservePhasePrompt(a *App, key phaseGrantKey, guard *controlResumeGuard, explicit bool) (uint64, error) {
	a.confirm.mu.Lock()
	defer a.confirm.mu.Unlock()
	var tok uint64
	err := a.withControlGuardLocked(guard, func() {
		if a.confirm.protectedPhaseInFlight == nil {
			a.confirm.protectedPhaseInFlight = map[phaseGrantKey]uint64{}
		}
		if explicit || a.confirm.protectedPhaseInFlight[key] == 0 {
			a.confirm.inFlightSeq++
			tok = a.confirm.inFlightSeq
			a.confirm.protectedPhaseInFlight[key] = tok
		}
	})
	return tok, err
}

// The zero token is reserved for direct actions without a pending UI reply.
func (c *confirmController) acceptsReplyLocked(key phaseGrantKey, tok uint64) bool {
	return tok == 0 || c.protectedPhaseInFlight[key] == tok
}

func (c *confirmController) releasePrompt(key phaseGrantKey, tok uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.protectedPhaseInFlight[key] == tok {
		delete(c.protectedPhaseInFlight, key)
	}
}
