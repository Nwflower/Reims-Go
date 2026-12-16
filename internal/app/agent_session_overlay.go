package app

import (
	"context"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host/sessionoverlay"
	"github.com/Nwflower/reims-go/internal/i18n"
)

const sessionDiscoverGraceWindow = 30 * time.Second

func (a *App) hasUnboundAgentSession() bool {
	type unboundRef struct {
		vmKey        string
		driverID     string
		vmName       string
		startedAt    time.Time
		unboundSince time.Time
	}
	a.sessions.mu.Lock()
	var unbound []unboundRef
	for key, s := range a.sessions.active {
		if s != nil && s.lastOverlayPID == 0 {
			unbound = append(unbound, unboundRef{
				vmKey:        key,
				driverID:     s.driverID,
				vmName:       s.vmName,
				startedAt:    s.startedAt,
				unboundSince: s.unboundSince,
			})
		}
	}
	a.sessions.mu.Unlock()
	if len(unbound) == 0 {
		return false
	}

	now := time.Now()
	a.mu.Lock()
	var activeTransitions map[string]string
	if len(a.vm.transitions) > 0 {
		activeTransitions = make(map[string]string, len(a.vm.transitions))
		for k, v := range a.vm.transitions {
			activeTransitions[k] = v
		}
	}
	var cachedStates map[string]string
	if len(a.vm.lastVMs) > 0 {
		cachedStates = make(map[string]string, len(a.vm.lastVMs))
		for _, vm := range a.vm.lastVMs {
			cachedStates[vmKeyForDriver(vm.DriverID, vm.Name)] = vm.State
		}
	}
	a.mu.Unlock()

	for _, u := range unbound {
		if tr := activeTransitions[u.vmKey]; tr == "starting" || tr == "resuming" {
			return true
		}
		since := u.unboundSince
		if since.IsZero() {
			since = u.startedAt
		}
		state, known := cachedStates[u.vmKey]
		if !known {
			if now.Sub(since) < sessionDiscoverGraceWindow {
				return true
			}
			continue
		}
		if state == "running" && now.Sub(since) < sessionDiscoverGraceWindow {
			return true
		}
	}
	return false
}

// bindAgentSessionPID immediately attaches a freshly observed live VM PID to an
// active Agent session so the overlay appears without waiting for the next poll.
func (a *App) bindAgentSessionPID(vmKey string, pid uint32) {
	if vmKey == "" || pid == 0 {
		return
	}
	a.sessions.mu.Lock()
	sess := a.sessions.active[vmKey]
	if sess == nil || sess.lastOverlayPID == pid {
		a.sessions.mu.Unlock()
		return
	}
	sess.lastOverlayPID = pid
	sess.unboundSince = time.Time{}
	a.sessions.mu.Unlock()
	a.refreshAgentSessionVisualsWithPID(vmKey, pid)
	a.syncTakeoverTargets()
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

	pid, _ := a.probeFreshVMPID(vmKey, driverID, vmName)
	if pid > 0 {
		a.bindAgentSessionPID(vmKey, pid)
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
	if polled, ok := a.polledVMForDriver(sess.driverID, sess.vmName); ok {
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

func isMachineStageID(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r > 127 || unicode.IsSpace(r) {
			return false
		}
	}
	return strings.ContainsAny(s, "_-.") || strings.HasPrefix(strings.ToLower(s), "stage") || strings.HasPrefix(strings.ToLower(s), "step")
}

func stageKnownName(loc i18n.Locale, slug string) string {
	s := strings.ToLower(strings.Trim(slug, "_-. "))
	switch {
	case s == "":
		return ""
	case strings.Contains(s, "preflight") || strings.Contains(s, "prepare") || strings.Contains(s, "init"):
		return i18n.T(loc, "agent.session.stage.preflight")
	case strings.Contains(s, "reboot") || strings.Contains(s, "restart"):
		return i18n.T(loc, "agent.session.stage.reboot")
	case strings.Contains(s, "recovery") || strings.Contains(s, "boot"):
		return i18n.T(loc, "agent.session.stage.boot_recovery")
	case strings.Contains(s, "offline_terminal") || strings.Contains(s, "terminal"):
		return i18n.T(loc, "agent.session.stage.offline_terminal")
	case strings.Contains(s, "disk") || strings.Contains(s, "erase") || strings.Contains(s, "format") || strings.Contains(s, "apfs"):
		return i18n.T(loc, "agent.session.stage.disk_utility")
	case strings.Contains(s, "install_wait"):
		return i18n.T(loc, "agent.session.stage.install_wait")
	case strings.Contains(s, "finish_install"):
		return i18n.T(loc, "agent.session.stage.finish_install")
	case strings.Contains(s, "tools") || strings.Contains(s, "post_install") || strings.Contains(s, "guest"):
		return i18n.T(loc, "agent.session.stage.guest_tools")
	case strings.Contains(s, "reinstall") || strings.Contains(s, "install_macos") || strings.Contains(s, "macos_install") || s == "install":
		return i18n.T(loc, "agent.session.stage.install_macos")
	case strings.Contains(s, "setup") || strings.Contains(s, "assistant") || strings.Contains(s, "oobe"):
		return i18n.T(loc, "agent.session.stage.setup_assistant")
	case strings.Contains(s, "account") || strings.Contains(s, "user") || strings.Contains(s, "provision"):
		return i18n.T(loc, "agent.session.stage.account")
	case strings.Contains(s, "desktop") || strings.Contains(s, "verify"):
		return i18n.T(loc, "agent.session.stage.desktop")
	case strings.Contains(s, "complete") || strings.Contains(s, "done") || strings.Contains(s, "finish"):
		return i18n.T(loc, "agent.session.stage.completed")
	default:
		return ""
	}
}

func humanizeStageSlug(slug string) string {
	parts := strings.FieldsFunc(slug, func(r rune) bool {
		return r == '_' || r == '-' || r == '.'
	})
	for i, p := range parts {
		if len(p) == 0 {
			continue
		}
		lower := strings.ToLower(p)
		switch lower {
		case "macos":
			parts[i] = "macOS"
		case "ocr", "apfs", "vm", "ui", "ssh":
			parts[i] = strings.ToUpper(lower)
		default:
			parts[i] = strings.ToUpper(lower[:1]) + lower[1:]
		}
	}
	return strings.Join(parts, " ")
}

func formatSessionStage(loc i18n.Locale, rawStage string) string {
	raw := strings.TrimSpace(rawStage)
	if raw == "" {
		return ""
	}
	if !isMachineStageID(raw) {
		return raw
	}
	lower := strings.ToLower(raw)
	stepNum := ""
	rest := raw
	for _, prefix := range []string{"stage", "step"} {
		if strings.HasPrefix(lower, prefix) {
			tail := raw[len(prefix):]
			tail = strings.TrimLeft(tail, "_-.")
			digits := 0
			for digits < len(tail) && tail[digits] >= '0' && tail[digits] <= '9' {
				digits++
			}
			if digits > 0 {
				if n, err := strconv.Atoi(tail[:digits]); err == nil {
					if n > 0 {
						stepNum = strconv.Itoa(n)
					}
					rest = tail[digits:]
					if len(rest) >= 2 && ((rest[0] >= 'a' && rest[0] <= 'z') || (rest[0] >= 'A' && rest[0] <= 'Z')) &&
						(rest[1] == '_' || rest[1] == '-' || rest[1] == '.') {
						rest = rest[1:]
					}
					rest = strings.TrimLeft(rest, "_-.")
				}
			}
			break
		}
	}
	name := stageKnownName(loc, rest)
	if name == "" {
		name = humanizeStageSlug(rest)
	}
	if stepNum != "" && name != "" {
		return i18n.M(loc, "agent.session.step_numbered", i18n.Vars{"num": stepNum, "name": name})
	}
	if name != "" {
		return name
	}
	return raw
}

func (a *App) sessionOverlayStep(loc i18n.Locale, view AgentSessionView) string {
	if strings.EqualFold(strings.TrimSpace(view.Status), "completed") {
		return i18n.T(loc, "agent.session.stage.completed")
	}
	if step := formatSessionStage(loc, view.Stage); step != "" {
		return step
	}
	if view.Phase == driver.PhaseInstaller || view.Phase == driver.PhaseRecovery {
		return i18n.M(loc, "err.computer_use.phase."+view.Phase, nil)
	}
	if view.PausedForUser || view.TakeoverPaused {
		return i18n.T(loc, "agent.session.step_paused")
	}
	return i18n.T(loc, "agent.session.step_running")
}

func (a *App) sessionOverlayStatusLine(loc i18n.Locale, view AgentSessionView, stepText string) string {
	switch {
	case view.TakeoverManualWait:
		return i18n.T(loc, "agent.session.takeover_manual")
	case view.TakeoverPaused && view.TakeoverRemainSec > 0:
		return i18n.M(loc, "agent.session.takeover_countdown", i18n.Vars{"seconds": view.TakeoverRemainSec})
	case view.PausedForUser && view.Message != "":
		return view.Message
	case view.PausedForUser:
		return i18n.T(loc, "agent.session.paused_manual")
	case view.InputLocked && view.Message != "":
		return i18n.T(loc, "agent.session.locked_prefix") + view.Message
	case view.InputLocked:
		return i18n.T(loc, "agent.session.locked_status")
	case view.Message != "":
		return view.Message
	case view.PluginName != "" && view.PluginName != stepText:
		return view.PluginName
	default:
		return ""
	}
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

func (a *App) refreshAgentSessionVisuals(vmKey string) {
	a.refreshAgentSessionVisualsWithPID(vmKey, 0)
}

func (a *App) probeFreshVMPID(vmKey, driverID, vmName string) (uint32, bool) {
	now := time.Now()
	a.sessions.mu.Lock()
	sess := a.sessions.active[vmKey]
	if sess == nil || (!sess.lastPIDProbeAt.IsZero() && now.Sub(sess.lastPIDProbeAt) < 300*time.Millisecond) {
		a.sessions.mu.Unlock()
		return 0, false
	}
	sess.lastPIDProbeAt = now
	a.sessions.mu.Unlock()

	pctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	vms, err := a.listVMsInternal(pctx)
	cancel()
	if err != nil {
		return 0, false
	}
	wantDriver := driver.CanonicalDriverID(driverID)
	if wantDriver == "" {
		wantDriver = driver.BuiltinReimsMacOSDriverID
	}
	for _, vm := range vms {
		if vm.Name == vmName && driver.CanonicalDriverID(vm.DriverID) == wantDriver && vm.State == "running" && vm.PID != nil && *vm.PID > 0 {
			a.mu.Lock()
			a.vm.lastVMs = append([]driver.VMListItem(nil), vms...)
			a.vm.lastVMsAt = time.Now()
			a.mu.Unlock()
			return uint32(*vm.PID), true
		}
	}
	return 0, true
}

func (a *App) refreshAgentSessionVisualsWithPID(vmKey string, pidHint uint32) {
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
	pid := pidHint
	vmStopped := false
	if pid == 0 {
		if polled, ok := a.polledVMForDriver(target.DriverID, target.VMName); ok {
			if polled.State == "running" && polled.PID != nil && *polled.PID > 0 {
				pid = uint32(*polled.PID)
			} else if polled.State == "stopped" || polled.State == "suspended" {
				vmStopped = true
			}
		}
	}
	probed := false
	if pid == 0 {
		// Bypass the stale 13s polled cache right after VM start/restart so the
		// floating island attaches to the QEMU window immediately.
		pid, probed = a.probeFreshVMPID(vmKey, target.DriverID, target.VMName)
	}
	a.sessions.mu.Lock()
	if sess := a.sessions.active[vmKey]; sess != nil {
		if pid > 0 {
			sess.lastOverlayPID = pid
			sess.unboundSince = time.Time{}
		} else if probed || vmStopped {
			if sess.lastOverlayPID != 0 {
				sess.unboundSince = time.Now()
			}
			sess.lastOverlayPID = 0
		} else {
			// Probe was rate-limited or transiently failed; preserve any already-bound PID
			// so concurrent refreshes cannot clobber a freshly bound live PID back to 0.
			pid = sess.lastOverlayPID
		}
	}
	a.sessions.mu.Unlock()

	loc := a.computerUseLocale()
	completed := strings.EqualFold(strings.TrimSpace(target.Status), "completed")
	title, _ := a.sessionBannerText(loc, *target)
	if completed {
		if strings.TrimSpace(target.PluginName) != "" {
			title = strings.TrimSpace(target.PluginName)
		} else {
			title = i18n.T(loc, "agent.session.completed_title")
		}
	}
	stepText := a.sessionOverlayStep(loc, *target)
	status := a.sessionOverlayStatusLine(loc, *target, stepText)
	paused := target.PausedForUser || target.TakeoverPaused
	if ov := a.ensureSessionOverlay(); ov != nil {
		ov.Upsert(sessionoverlay.State{
			VMKey:         vmKey,
			PID:           pid,
			Locale:        string(loc),
			Title:         title,
			StepBadge:     i18n.T(loc, "agent.session.step_badge"),
			StepText:      stepText,
			StatusLine:    status,
			Completed:     completed,
			CanPause:      !paused && !completed,
			PauseLabel:    i18n.T(loc, "agent.session.pause"),
			CanResume:     paused && !completed,
			ResumeLabel:   i18n.T(loc, "agent.session.resume"),
			StopLabel:     i18n.T(loc, "agent.session.stop"),
			CloseLabel:    i18n.T(loc, "agent.session.close"),
			CollapseLabel: i18n.T(loc, "agent.session.collapse"),
			InputLocked:   target.InputLocked && !completed,
			Dark:          dark,
		})
	}
}

func (a *App) syncAgentSessionsOnPoll() {
	a.cleanupStaleCompletedOverlays()
	sessions := a.activeAgentSessions()
	if len(sessions) == 0 {
		return
	}
	a.syncTakeoverTargets()
	for _, s := range sessions {
		a.refreshAgentSessionVisuals(s.VMKey)
	}
}

func (a *App) cleanupStaleCompletedOverlays() {
	a.sessions.mu.Lock()
	if len(a.sessions.completedOverlays) == 0 {
		a.sessions.mu.Unlock()
		return
	}
	snapshot := make(map[string]completedOverlayEntry, len(a.sessions.completedOverlays))
	for k, v := range a.sessions.completedOverlays {
		snapshot[k] = v
	}
	a.sessions.mu.Unlock()

	for key, ent := range snapshot {
		polled, ok := a.polledVMForDriver(ent.driverID, ent.vmName)
		alive := ok && polled.State == "running" && polled.PID != nil && *polled.PID > 0
		if !alive || (ent.pid > 0 && uint32(*polled.PID) != ent.pid) {
			a.dismissCompletedOverlay(key)
		}
	}
}
