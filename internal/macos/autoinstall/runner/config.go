package runner

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Stage identifiers for the Stage 0–6 offline auto-install state machine.
const (
	StagePreflight       = "stage0_preflight"
	StageBootRecovery    = "stage1_boot_recovery"
	StageOfflineTerminal = "stage2a_offline_terminal"
	StageInstallWait     = "stage3_install_wait"
	StageFinishInstall   = "stage4_finish_install"
	StageSetupAssistant  = "stage5_setup_assistant"
	StageDesktopReady    = "stage6_desktop_ready"
)

// RunStatus identifies the current lifecycle state of an auto-install run.
const (
	StatusIdle          = "idle"
	StatusRunning       = "running"
	StatusPausedForUser = "paused_for_user"
	StatusCompleted     = "completed"
	StatusFailed        = "failed"
	StatusStopped       = "stopped"
)

// RunMode controls how far the automation state machine runs.
const (
	ModeFull         = "full"
	ModeRecoveryOnly = "recovery_only"
)

// RunConfig carries non-secret installation preferences for one VM.
// The account password is NEVER stored here; it lives solely in host credential
// storage under SecretSetting and is injected via `host/console.typeSecret`.
type RunConfig struct {
	VM                   string `json:"vm"`
	Mode                 string `json:"mode,omitempty"`       // "recovery_only" | "full"
	GuestLang            string `json:"guest_lang,omitempty"` // e.g. "zh-Hans:0", "en-US:0"
	FullName             string `json:"full_name"`
	AccountName          string `json:"account_name"`
	SecretSetting        string `json:"secret_setting,omitempty"` // default "account_password"
	Region               string `json:"region,omitempty"`
	Appearance           string `json:"appearance,omitempty"` // "auto" | "light" | "dark"
	AgeRange             string `json:"age_range,omitempty"`  // e.g. "adult"
	SLAAccepted          bool   `json:"sla_accepted"`
	SaveUnlockCredential bool   `json:"save_unlock_credential,omitempty"`
	OCRBackend           string `json:"ocr_backend,omitempty"`
	CustomOCRMirror      string `json:"custom_ocr_mirror,omitempty"`
	HasProvisionDisk     bool   `json:"has_provision_disk,omitempty"`
}

// IsRecoveryOnly reports whether this run stops cleanly once macOS exits Recovery
// and boots into installed macOS (Setup Assistant / Login Screen / Desktop).
func (c RunConfig) IsRecoveryOnly() bool {
	return strings.EqualFold(strings.TrimSpace(c.Mode), ModeRecoveryOnly)
}

var reAccountName = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// ValidateConfig enforces Stage 0 preflight invariants: US `:0` keyboard layout
// compatibility, explicit Apple SLA confirmation, and (in full mode) visible
// ASCII account names.
func ValidateConfig(cfg *RunConfig) error {
	if cfg == nil {
		return errors.New("config is required")
	}
	cfg.VM = strings.TrimSpace(cfg.VM)
	if cfg.VM == "" {
		return errors.New("vm reference is required")
	}
	if len(cfg.VM) > 256 || !isValidVMRefString(cfg.VM) {
		return errors.New("vm reference contains invalid characters")
	}
	cfg.Mode = strings.ToLower(strings.TrimSpace(cfg.Mode))
	cfg.FullName = strings.TrimSpace(cfg.FullName)
	cfg.AccountName = strings.ToLower(strings.TrimSpace(cfg.AccountName))
	if cfg.Mode == "" {
		if cfg.FullName == "" && cfg.AccountName == "" {
			cfg.Mode = ModeRecoveryOnly
		} else {
			cfg.Mode = ModeFull
		}
	}
	if cfg.Mode != ModeRecoveryOnly && cfg.Mode != ModeFull {
		return fmt.Errorf("unsupported mode %q (want %s or %s)", cfg.Mode, ModeRecoveryOnly, ModeFull)
	}
	if cfg.Mode == ModeFull {
		if cfg.FullName == "" || !isPrintableASCII(cfg.FullName) {
			return errors.New("full_name must be non-empty printable ASCII")
		}
		if !reAccountName.MatchString(cfg.AccountName) {
			return errors.New("account_name must start with a lowercase ASCII letter and contain only [a-z0-9_-]")
		}
		if strings.TrimSpace(cfg.SecretSetting) == "" {
			cfg.SecretSetting = "account_password"
		}
	}
	if strings.TrimSpace(cfg.GuestLang) == "" {
		cfg.GuestLang = "zh-Hans:0"
	}
	if !strings.HasSuffix(cfg.GuestLang, ":0") {
		return fmt.Errorf("guest_lang %q must use the :0 US keyboard layout to avoid IME interception", cfg.GuestLang)
	}
	if !cfg.SLAAccepted {
		return errors.New("explicit Apple SLA confirmation is required before starting auto-install")
	}
	switch strings.ToLower(strings.TrimSpace(cfg.Appearance)) {
	case "", "auto", "light", "dark":
	default:
		return fmt.Errorf("unsupported appearance %q (want auto, light, or dark)", cfg.Appearance)
	}
	return nil
}

func isPrintableASCII(s string) bool {
	for _, r := range s {
		if r < 0x20 || r > 0x7E {
			return false
		}
	}
	return true
}

func isValidVMRefString(s string) bool {
	if s == "." || s == ".." {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7F {
			return false
		}
	}
	return true
}
