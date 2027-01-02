package vm

import (
	"strings"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host/sessionoverlay"
	"github.com/Nwflower/reims-go/internal/i18n"
)

type SessionView struct {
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

func (view SessionView) Step(loc i18n.Locale) string {
	if strings.EqualFold(strings.TrimSpace(view.Status), "completed") {
		return i18n.T(loc, "agent.session.stage.completed")
	}
	if step := FormatSessionStage(loc, view.Stage); step != "" {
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

func (view SessionView) StatusLine(loc i18n.Locale, stepText string) string {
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

func (view SessionView) BannerText(loc i18n.Locale) string {
	var title string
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
	return title
}

func (target SessionView) Overlay(loc i18n.Locale, pid uint32, dark bool) sessionoverlay.State {
	vmKey := target.VMKey
	completed := strings.EqualFold(strings.TrimSpace(target.Status), "completed")
	title := target.BannerText(loc)
	if completed {
		if strings.TrimSpace(target.PluginName) != "" {
			title = strings.TrimSpace(target.PluginName)
		} else {
			title = i18n.T(loc, "agent.session.completed_title")
		}
	}
	stepText := target.Step(loc)
	status := target.StatusLine(loc, stepText)
	paused := target.PausedForUser || target.TakeoverPaused
	return sessionoverlay.State{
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
	}
}
