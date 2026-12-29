// Package reclaim implements host resource reclamation for Windows (Tier A
// Restart Manager Broker + Tier B graceful WM_CLOSE & authorized relaunch) and
// Linux (non-frozen cgroup v2 scope isolation) per docs/specs/native-mode-windows-v1.md.
package reclaim

import (
	"errors"
	"fmt"
	"strings"
)

var (
	// ErrRMBlocked indicates Windows Restart Manager was blocked by HIPS/EDR or
	// session limits (e.g. ERROR_WRITE_FAULT 29, ERROR_ACCESS_DENIED 5,
	// ERROR_MAX_SESSIONS_REACHED 353) and callers should downgrade to Tier B.
	ErrRMBlocked = errors.New("windows restart manager blocked; downgrade to Tier B")
	// ErrRMUnverified indicates an RM session did not pass pre-shutdown exact-batch
	// verification and is strictly forbidden from calling RmShutdown.
	ErrRMUnverified = errors.New("restart manager session failed pre-shutdown verification")
)

const (
	winErrAccessDenied       uint32 = 5
	winErrWriteFault         uint32 = 29
	winErrMaxSessionsReached uint32 = 353
)

// IsRMBlockedError reports whether a Win32 error code from RmStartSession
// indicates HIPS/EDR interference or RM session exhaustion requiring Tier B.
func IsRMBlockedError(winErr uint32) bool {
	switch winErr {
	case winErrAccessDenied, winErrWriteFault, winErrMaxSessionsReached:
		return true
	default:
		return false
	}
}

// exactDenylist names critical OS, shell, EDR/AV, IME, audio/network, and
// Reims processes that MUST NEVER be closed, suspended, or registered with RM.
var exactDenylist = map[string]bool{
	// Core Windows & shell
	"csrss.exe": true, "dwm.exe": true, "winlogon.exe": true, "lsass.exe": true,
	"services.exe": true, "smss.exe": true, "explorer.exe": true, "svchost.exe": true,
	"sihost.exe": true, "fontdrvhost.exe": true, "conhost.exe": true, "taskhostw.exe": true,
	"runtimebroker.exe": true, "shellexperiencehost.exe": true, "startmenuexperiencehost.exe": true,
	"searchhost.exe": true, "lockapp.exe": true, "logonui.exe": true, "wininit.exe": true,
	"system": true, "registry": true, "memory compression": true,
	// Security / EDR / AV
	"hipsdaemon.exe": true, "hipstray.exe": true, "hipsmain.exe": true, "usysdiag.exe": true,
	"msmpeng.exe": true, "mpdefendercoreservice.exe": true, "nissrv.exe": true,
	"securityhealthservice.exe": true, "securityhealthsystray.exe": true,
	"360tray.exe": true, "zhudongfangyu.exe": true,
	// IME / input
	"ctfmon.exe": true, "textinputhost.exe": true, "chsime.exe": true,
	"chxreadingstringime.exe": true, "inputpersonalization.exe": true,
	// Audio / GPU / Network host helpers
	"audiodg.exe": true, "wlanext.exe": true, "nvcontainer.exe": true,
	"nvdisplay.container.exe": true, "igfxem.exe": true, "igfxtray.exe": true,
	// Reims supervision & VM runtimes
	"reims-go.exe": true, "reims-native-agent.exe": true, "reims-vmm.exe": true,
	"reims-ctl.exe": true, "reims-util.exe": true,
}

var prefixDenylist = []string{
	"huorong", "sogou", "baiduime", "qqpinyin",
	"crowdstrike", "csfalcon", "sentinel",
	"reims-driver-", "qemu-system-", "reims-go-", "reims-host",
}

// imageBaseName extracts the filename component across both '/' and '\'
// separators so denylist checks behave identically on Windows and Linux.
func imageBaseName(imagePath string) string {
	trimmed := strings.TrimSpace(imagePath)
	if trimmed == "" {
		return ""
	}
	trimmed = strings.TrimRight(trimmed, `/\`)
	if idx := strings.LastIndexAny(trimmed, `/\`); idx >= 0 {
		trimmed = trimmed[idx+1:]
	}
	return strings.ToLower(trimmed)
}

// IsDenylistedImage reports whether imagePath belongs to the mandatory
// non-bypassable denylist of OS, shell, EDR, IME, helper, or Reims binaries.
func IsDenylistedImage(imagePath string) bool {
	base := imageBaseName(imagePath)
	if base == "" || base == "." {
		return true
	}
	if exactDenylist[base] {
		return true
	}
	for _, pfx := range prefixDenylist {
		if strings.HasPrefix(base, pfx) {
			return true
		}
	}
	return false
}

// RMCandidateInfo describes one process inspected by RmGetList before shutdown.
type RMCandidateInfo struct {
	PID             uint32
	CreateTime100ns int64
	ImagePath       string
	TSSessionID     uint32
	Restartable     bool
	RebootReason    uint32
	Elevated        bool
}

// SkippedTarget explains why a candidate process was excluded from reclamation.
type SkippedTarget struct {
	PID       uint32
	ImagePath string
	Reason    string
}

// FilterRMCandidates enforces all four mandatory Tier A Restart Manager safety
// gates from native-mode-windows-v1.md §5.1:
//  1. RM_REBOOT_REASON == 0
//  2. bRestartable != 0
//  3. TSSessionId == currentTSSessionID
//  4. Non-elevated, not denylisted, and not in protectedPIDs
func FilterRMCandidates(candidates []RMCandidateInfo, currentTSSessionID uint32, protectedPIDs map[uint32]bool) (eligible []RMCandidateInfo, skipped []SkippedTarget) {
	for _, c := range candidates {
		switch {
		case c.PID == 0 || protectedPIDs[c.PID]:
			skipped = append(skipped, SkippedTarget{PID: c.PID, ImagePath: c.ImagePath, Reason: "protected_pid"})
		case IsDenylistedImage(c.ImagePath):
			skipped = append(skipped, SkippedTarget{PID: c.PID, ImagePath: c.ImagePath, Reason: "denylisted"})
		case c.Elevated:
			skipped = append(skipped, SkippedTarget{PID: c.PID, ImagePath: c.ImagePath, Reason: "elevated"})
		case c.RebootReason != 0:
			skipped = append(skipped, SkippedTarget{PID: c.PID, ImagePath: c.ImagePath, Reason: "reboot_reason_nonzero"})
		case !c.Restartable:
			skipped = append(skipped, SkippedTarget{PID: c.PID, ImagePath: c.ImagePath, Reason: "not_restartable"})
		case currentTSSessionID == 0 || c.TSSessionID != currentTSSessionID:
			skipped = append(skipped, SkippedTarget{PID: c.PID, ImagePath: c.ImagePath, Reason: "cross_ts_session"})
		default:
			eligible = append(eligible, c)
		}
	}
	return eligible, skipped
}

// VerifyRMExactBatch verifies that an execution RM session's re-enumerated
// RmGetList output passes all four safety gates with zero skipped entries AND
// matches the exact expected (PID, CreateTime100ns) set with no extra processes.
func VerifyRMExactBatch(expected, actual []RMCandidateInfo, currentTSSessionID uint32, protectedPIDs map[uint32]bool) error {
	if len(expected) == 0 || len(actual) == 0 {
		return fmt.Errorf("%w: empty RM batch", ErrRMUnverified)
	}
	eligible, skipped := FilterRMCandidates(actual, currentTSSessionID, protectedPIDs)
	if len(skipped) > 0 {
		return fmt.Errorf("%w: %d ineligible process(es) present in execution session (first: pid=%d reason=%s)",
			ErrRMUnverified, len(skipped), skipped[0].PID, skipped[0].Reason)
	}
	type pidKey struct {
		pid uint32
		ct  int64
	}
	want := make(map[pidKey]bool, len(expected))
	for _, e := range expected {
		if e.PID == 0 || e.CreateTime100ns == 0 {
			return fmt.Errorf("%w: expected entry lacks verified process identity", ErrRMUnverified)
		}
		want[pidKey{pid: e.PID, ct: e.CreateTime100ns}] = true
	}
	if len(eligible) != len(want) {
		return fmt.Errorf("%w: batch size mismatch (actual=%d, expected=%d)", ErrRMUnverified, len(eligible), len(want))
	}
	seen := make(map[pidKey]bool, len(eligible))
	for _, a := range eligible {
		k := pidKey{pid: a.PID, ct: a.CreateTime100ns}
		if !want[k] || seen[k] {
			return fmt.Errorf("%w: unexpected process pid=%d in execution session", ErrRMUnverified, a.PID)
		}
		seen[k] = true
	}
	return nil
}
