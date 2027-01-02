package vm

import (
	"strconv"
	"strings"
	"unicode"

	"github.com/Nwflower/reims-go/internal/i18n"
)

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

func StageKnownName(loc i18n.Locale, slug string) string {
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

func FormatSessionStage(loc i18n.Locale, rawStage string) string {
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
	name := StageKnownName(loc, rest)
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
