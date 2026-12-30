package app

import (
	"cmp"
	"context"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host/sessionoverlay"
	"github.com/Nwflower/reims-go/internal/i18n"
	vmsvc "github.com/Nwflower/reims-go/internal/service/vm"
)

const sessionDiscoverGraceWindow = 30 * time.Second

func (a *App) hasUnboundAgentSession() bool {
	a.sessions.mu.Lock()
	unbound := make(map[string]time.Time)
	for key, s := range a.sessions.active {
		if s != nil && s.lastOverlayPID == 0 {
			unbound[key] = cmp.Or(s.unboundSince, s.startedAt)
		}
	}
	a.sessions.mu.Unlock()
	if len(unbound) == 0 {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	live := a.vm.live
	if live == nil {
		live = vmsvc.Index(a.vm.lastVMs)
	}
	for key, since := range unbound {
		tr := a.vm.transitions[key]
		vm, known := live[key]
		if tr == "starting" || tr == "resuming" || (!known || vm.State == "running") && time.Since(since) < sessionDiscoverGraceWindow {
			return true
		}
	}
	return false
}

// Called with sessions.mu held. A scan may have become obsolete while
// rendering other windows or waiting for a protected-phase confirmation.
func currentPIDSource(a *App, s *agentSession, source vmsvc.Observation) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return source.Key == inventoryKeyLocked(a) && source.Order >= max(s.lastPIDOrder, a.vm.observed.Order, a.vm.preview.Order)
}

func sessionRequest(request ...context.Context) context.Context {
	if len(request) != 0 && request[0] != nil {
		return request[0]
	}
	return context.Background()
}

// Record both positive bindings and removals under sessions.mu, even when
// the takeover monitor publishes the observation before the overlay does.
func recordSessionPID(s *agentSession, pid uint32, order uint64) {
	if pid > 0 {
		s.unboundSince = time.Time{}
	} else if s.lastOverlayPID != 0 {
		s.unboundSince = time.Now()
	}
	s.lastOverlayPID, s.lastPIDOrder = pid, order
}

func (a *App) bindAgentSessionPID(vmKey string, pid uint32, source vmsvc.Observation, request ...context.Context) {
	a.sessions.mu.Lock()
	s := a.sessions.active[vmKey]
	if s == nil || pid == 0 || !currentPIDSource(a, s, source) {
		a.sessions.mu.Unlock()
		return
	}
	changed := s.lastOverlayPID != pid
	recordSessionPID(s, pid, source.Order)
	a.sessions.mu.Unlock()
	if changed {
		a.refreshAgentSessionVisualsWithPID(sessionRequest(request...), vmKey, pid, source)
		a.syncTakeoverTargets(request...)
	}
}

// refreshActiveAgentSessionAfterStart refreshes overlay PID binding and input
// lock targets immediately after a VM starts, resumes, or restarts.
func (a *App) refreshActiveAgentSessionAfterStart(vmKey string) {
	if !a.hasActiveAgentSession(vmKey) {
		return
	}
	a.refreshAgentSessionVisuals(vmKey)
	a.syncTakeoverTargets()
}

// rebindAgentSessionAfterRestart clears any stale pre-restart PID cache on the
// active session, probes the freshly launched VM PID, and rebinds the overlay
// and input lock to the new VM window immediately.
func (a *App) rebindAgentSessionAfterRestart(vmKey string) uint32 {
	a.sessions.mu.Lock()
	sess := a.sessions.active[vmKey]
	if sess == nil {
		a.sessions.mu.Unlock()
		return 0
	}
	sess.lastOverlayPID = 0
	sess.unboundSince = time.Now()
	sess.lastPIDProbeAt = time.Time{}
	driverID := sess.driverID
	vmName := sess.vmName
	a.sessions.mu.Unlock()

	pid, _, source := a.sessionPID(vmKey, driverID, vmName)
	if pid > 0 {
		a.bindAgentSessionPID(vmKey, pid, source)
		return pid
	}
	a.refreshActiveAgentSessionAfterStart(vmKey)
	return 0
}

func (a *App) isCompletedOverlay(vmKey string) bool {
	a.sessions.mu.Lock()
	defer a.sessions.mu.Unlock()
	_, ok := a.sessions.completedOverlays[vmKey]
	return ok
}

func (a *App) dismissCompletedOverlay(vmKey string) {
	if vmKey == "" {
		return
	}
	a.sessions.mu.Lock()
	delete(a.sessions.completedOverlays, vmKey)
	ov := a.sessions.overlay
	a.sessions.mu.Unlock()
	if ov != nil {
		ov.Remove(vmKey)
	}
}

func (a *App) dismissCompletedOverlayByUser(vmKey string) {
	if vmKey == "" {
		return
	}
	a.sessions.mu.Lock()
	ent, had := a.sessions.completedOverlays[vmKey]
	delete(a.sessions.completedOverlays, vmKey)
	ov := a.sessions.overlay
	a.sessions.mu.Unlock()
	if ov != nil {
		ov.Remove(vmKey)
	}
	if had && ent.vmName != "" && isMacOSDriverID(ent.driverID) {
		a.markInstallGuideRecheck(ent.vmName)
		a.wakePoll()
	}
}

func (a *App) completedSessionOverlayState(loc i18n.Locale, sess *agentSession, pid uint32, dark bool) sessionoverlay.State {
	title := strings.TrimSpace(sess.pluginName)
	if title == "" {
		title = i18n.T(loc, "agent.session.completed_title")
	}
	statusLine := strings.TrimSpace(sess.message)
	if statusLine == "" {
		statusLine = i18n.T(loc, "agent.session.completed_status")
	}
	return sessionoverlay.State{
		VMKey:         sess.vmKey,
		PID:           pid,
		Locale:        string(loc),
		Title:         title,
		StepBadge:     i18n.T(loc, "agent.session.step_badge"),
		StepText:      i18n.T(loc, "agent.session.stage.completed"),
		StatusLine:    statusLine,
		Completed:     true,
		CanPause:      false,
		CanResume:     false,
		CloseLabel:    i18n.T(loc, "agent.session.close"),
		CollapseLabel: i18n.T(loc, "agent.session.collapse"),
		InputLocked:   false,
		Dark:          dark,
	}
}

func (a *App) showCompletedSessionOverlay(sess *agentSession) {
	if sess == nil {
		return
	}
	a.mu.Lock()
	hasWindow := a.ctx != nil
	dark := a.shell.themeMode != "light"
	a.mu.Unlock()
	if !hasWindow {
		return
	}
	pid := sess.lastOverlayPID
	scan := readSnapshot(a, context.Background())
	if polled, ok := scan.Lookup(sess.driverID, sess.vmName); ok && scan.Order >= sess.lastPIDOrder {
		if polled.State == "running" && polled.PID != nil && *polled.PID > 0 {
			pid = uint32(*polled.PID)
		} else if polled.State == "stopped" || polled.State == "suspended" {
			pid = 0
		}
	}
	if pid == 0 {
		a.dismissCompletedOverlay(sess.vmKey)
		return
	}
	a.sessions.mu.Lock()
	if ent, ok := a.sessions.completedOverlays[sess.vmKey]; ok {
		ent.pid = pid
		a.sessions.completedOverlays[sess.vmKey] = ent
	}
	a.sessions.mu.Unlock()

	loc := a.computerUseLocale()
	if ov := a.ensureSessionOverlay(); ov != nil {
		ov.Upsert(a.completedSessionOverlayState(loc, sess, pid, dark))
	}
}

func stageKnownName(loc i18n.Locale, slug string) string { return vmsvc.StageKnownName(loc, slug) }

func (a *App) ensureSessionOverlay() sessionOverlay {
	a.sessions.mu.Lock()
	defer a.sessions.mu.Unlock()
	if a.sessions.overlay == nil && !a.sessions.shuttingDown {
		a.sessions.overlay = sessionoverlay.NewManager(sessionoverlay.Callbacks{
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
			OnDismiss: func(vmKey string) {
				a.dismissCompletedOverlayByUser(vmKey)
			},
		})
	}
	return a.sessions.overlay
}

func (a *App) refreshAgentSessionVisuals(vmKey string, request ...context.Context) {
	a.refreshAgentSessionVisualsWithPID(sessionRequest(request...), vmKey, 0, vmsvc.Observation{})
}

func (a *App) sessionPID(vmKey, driverID, vmName string, request ...context.Context) (uint32, bool, vmsvc.Observation) {
	a.mu.Lock()
	fresh := a.vm.pollFresh()
	if fresh && a.vm.live != nil {
		vm, source, err := a.vm.live[vmKey], a.vm.observed, a.vm.lastVMListErr
		a.mu.Unlock()
		if err != nil {
			return 0, false, vmsvc.Observation{}
		}
		return uint32(vm.RunningPID()), vm.State == "stopped" || vm.State == "suspended", source
	}
	a.mu.Unlock()
	if !fresh {
		a.sessions.mu.Lock()
		sess := a.sessions.active[vmKey]
		if sess == nil || time.Since(sess.lastPIDProbeAt) < 300*time.Millisecond {
			a.sessions.mu.Unlock()
			return 0, false, vmsvc.Observation{}
		}
		sess.lastPIDProbeAt = time.Now()
		a.sessions.mu.Unlock()
	}
	ctx, cancel := context.WithTimeout(sessionRequest(request...), 2*time.Second)
	defer cancel()
	scan := readSnapshot(a, ctx)
	if scan.Err != nil {
		return 0, false, vmsvc.Observation{}
	}
	vm, _ := scan.Lookup(driverID, vmName)
	return uint32(vm.RunningPID()), vm.State == "stopped" || vm.State == "suspended", scan.Observation
}

func (a *App) refreshAgentSessionVisualsWithPID(ctx context.Context, vmKey string, pidHint uint32, source vmsvc.Observation) {
	if ctx.Err() != nil {
		return
	}
	a.mu.Lock()
	hasWindow := a.ctx != nil
	dark := a.shell.themeMode != "light"
	a.mu.Unlock()
	if !hasWindow {
		return
	}
	var target *AgentSessionView
	for _, v := range a.activeAgentSessions() {
		if v.VMKey == vmKey {
			cp := v
			target = &cp
			break
		}
	}
	if target == nil {
		a.sessions.mu.Lock()
		ov := a.sessions.overlay
		a.sessions.mu.Unlock()
		if ov != nil && !a.isCompletedOverlay(vmKey) {
			ov.Remove(vmKey)
		}
		return
	}
	pid, stopped := pidHint, false
	if pid == 0 {
		pid, stopped, source = a.sessionPID(vmKey, target.DriverID, target.VMName, ctx)
	}
	if ctx.Err() == nil {
		renderSession(a, *target, pid, stopped, dark, source)
	}
}

func renderSession(a *App, target AgentSessionView, pid uint32, stopped, dark bool, source vmsvc.Observation) {
	a.sessions.publishMu.Lock()
	defer a.sessions.publishMu.Unlock()
	a.sessions.mu.Lock()
	s := a.sessions.active[target.VMKey]
	if s == nil || s.pluginID != target.PluginID || s.pausedForUser != target.PausedForUser || s.takeoverPaused != target.TakeoverPaused {
		a.sessions.mu.Unlock()
		return
	}
	if (pid > 0 || stopped) && currentPIDSource(a, s, source) {
		recordSessionPID(s, pid, source.Order)
	} else {
		pid = s.lastOverlayPID
	}
	a.sessions.mu.Unlock()
	if ov := a.ensureSessionOverlay(); ov != nil {
		ov.Upsert(vmsvc.SessionView(target).Overlay(a.computerUseLocale(), pid, dark))
	}
}

func (a *App) syncAgentSessionsOnPoll(live map[string]driver.VMListItem, sampledAt time.Time, source vmsvc.Observation) {
	a.cleanupStaleCompletedOverlays(live, sampledAt)
	sessions := a.activeAgentSessions()
	if len(sessions) == 0 {
		return
	}
	a.mu.Lock()
	hasWindow, dark := a.ctx != nil, a.shell.themeMode != "light"
	a.mu.Unlock()
	if !hasWindow {
		return
	}
	for _, s := range sessions {
		vm, known := live[s.VMKey]
		renderSession(a, s, uint32(vm.RunningPID()), !known || vm.State == "stopped" || vm.State == "suspended", dark, source)
	}
	applyTakeoverTargets(a, sessions, live, source, source.Order)
}

func (a *App) cleanupStaleCompletedOverlays(live map[string]driver.VMListItem, sampledAt time.Time) {
	a.sessions.mu.Lock()
	var remove []string
	for key, ent := range a.sessions.completedOverlays {
		if !sampledAt.IsZero() && ent.completedAt.After(sampledAt) {
			continue
		}
		if pid := live[key].RunningPID(); pid == 0 || (ent.pid > 0 && uint32(pid) != ent.pid) {
			delete(a.sessions.completedOverlays, key)
			remove = append(remove, key)
		}
	}
	ov := a.sessions.overlay
	a.sessions.mu.Unlock()
	if ov != nil {
		for _, key := range remove {
			ov.Remove(key)
		}
	}
}
