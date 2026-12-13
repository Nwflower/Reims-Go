package runner

import (
	"fmt"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/pkg/pluginsdk"
)

// WatchdogConfig controls anomaly early-stop thresholds.
type WatchdogConfig struct {
	BootLoopWindow      time.Duration // default 5m
	BootLoopThreshold   int           // default 3 XNU->guest-reset cycles
	Stage3StallTimeout  time.Duration // default 15m zero disk growth + frozen screen
	TotalInstallTimeout time.Duration // default 90m
}

func defaultWatchdogConfig() WatchdogConfig {
	return WatchdogConfig{
		BootLoopWindow:      5 * time.Minute,
		BootLoopThreshold:   3,
		Stage3StallTimeout:  15 * time.Minute,
		TotalInstallTimeout: 90 * time.Minute,
	}
}

const (
	// rebootEventDebounce prevents one guest reboot from being counted twice when
	// both ColdRebootCount and serial:xnu advance within seconds of each other.
	rebootEventDebounce = 15 * time.Second
	// healthyInstallDiskGrowthBytes is the disk write threshold in Stage 3 that
	// proves macOS installation made real payload progress (not a crash loop).
	healthyInstallDiskGrowthBytes = 32 * 1024 * 1024
)

// Watchdog observes telemetry and frame deltas to catch boot loops,
// fatal QEMU device errors, stalled installs, and total timeouts.
type Watchdog struct {
	cfg                WatchdogConfig
	startedAt          time.Time
	lastActivityAt     time.Time
	hasDiskBase        bool
	lastDiskBytes      int64
	diskBytesAtReboots int64
	lastXNUCount       int
	lastColdReboot     int
	rebaselinePending  bool
	lastRebootEventAt  time.Time
	rebootEvents       []time.Time
	lastTrippedQemuErr string
	ackedQemuErrors    map[string]bool
}

func NewWatchdog(cfg WatchdogConfig, now time.Time) *Watchdog {
	if cfg.BootLoopWindow <= 0 {
		cfg.BootLoopWindow = 5 * time.Minute
	}
	if cfg.BootLoopThreshold <= 0 {
		cfg.BootLoopThreshold = 3
	}
	if cfg.Stage3StallTimeout <= 0 {
		cfg.Stage3StallTimeout = 15 * time.Minute
	}
	if cfg.TotalInstallTimeout <= 0 {
		cfg.TotalInstallTimeout = 90 * time.Minute
	}
	return &Watchdog{
		cfg:            cfg,
		startedAt:      now,
		lastActivityAt: now,
	}
}

// ResetRebootWindow clears accumulated reboot-loop history (for example right
// before/after an intentional Stage 4 FinishInstall restart) while preserving
// previously acknowledged QEMU error lines so Stage 5/6 does not re-trip on
// the same historical log entries.
func (w *Watchdog) ResetRebootWindow(now time.Time) {
	w.rebootEvents = nil
	w.lastRebootEventAt = time.Time{}
	w.lastXNUCount = 0
	w.rebaselinePending = true
	w.lastActivityAt = now
	w.lastTrippedQemuErr = ""
}

// ResetAfterResume clears tripped boot-loop/stall/error history after the user
// clicks Resume so resuming does not immediately re-trip on stale counters or
// already-acknowledged QEMU log lines.
func (w *Watchdog) ResetAfterResume(now time.Time) {
	w.rebootEvents = nil
	w.lastRebootEventAt = time.Time{}
	w.rebaselinePending = true
	w.lastActivityAt = now
	if w.lastTrippedQemuErr != "" {
		if w.ackedQemuErrors == nil {
			w.ackedQemuErrors = map[string]bool{}
		}
		w.ackedQemuErrors[w.lastTrippedQemuErr] = true
		w.lastTrippedQemuErr = ""
	}
	if now.Sub(w.startedAt) >= w.cfg.TotalInstallTimeout {
		w.startedAt = now
	}
}

// Check evaluates the latest redacted telemetry and visual activity flag.
// Returns (reason, detail, tripped).
func (w *Watchdog) Check(now time.Time, tel pluginsdk.VMTelemetry, stage string, visualChanged bool) (string, string, bool) {
	if now.Sub(w.startedAt) > w.cfg.TotalInstallTimeout {
		return "install_timeout", fmt.Sprintf("auto-install exceeded %v total budget", w.cfg.TotalInstallTimeout), true
	}

	// Fatal QEMU errors abort immediately unless already acknowledged by Resume.
	for _, line := range tel.QemuErrors {
		if w.ackedQemuErrors != nil && w.ackedQemuErrors[line] {
			continue
		}
		low := strings.ToLower(line)
		if isBenignQemuAdvisory(low) {
			continue
		}
		if strings.Contains(low, "fatal:") || strings.Contains(low, "failed to ") || strings.Contains(low, "the device was reset") {
			w.lastTrippedQemuErr = line
			return "qemu_fatal_error", line, true
		}
	}

	// Track Stage 3 disk growth and activity before evaluating boot-loop state.
	diskGrew := tel.DiskDeltaBytes > 64*1024
	significantDiskGrowth := tel.DiskDeltaBytes >= healthyInstallDiskGrowthBytes
	if !w.hasDiskBase {
		w.hasDiskBase = true
		w.lastDiskBytes = tel.DiskBytes
		w.diskBytesAtReboots = tel.DiskBytes
	} else if tel.DiskBytes > w.lastDiskBytes+64*1024 {
		diskGrew = true
		w.lastDiskBytes = tel.DiskBytes
	}
	if tel.DiskBytes > w.diskBytesAtReboots+healthyInstallDiskGrowthBytes {
		significantDiskGrowth = true
	}
	if stage == StageInstallWait && significantDiskGrowth {
		// macOS startosinstall legitimately reboots 2–4 times while writing GBs
		// of OS payload; substantial disk growth proves healthy progress rather
		// than a kernel-panic boot loop.
		w.rebootEvents = nil
		w.diskBytesAtReboots = max(w.diskBytesAtReboots, tel.DiskBytes)
	}
	if diskGrew || tel.CPUPercent >= 3.0 || visualChanged {
		w.lastActivityAt = now
	}

	// Count XNU handoff / cold-reboot cycles inside the sliding boot-loop window,
	// deduplicating cold-reboot + serial:xnu signals belonging to the same reboot.
	xnuCount := 0
	for _, m := range tel.BootMilestones {
		if m.Key == "serial:xnu" {
			xnuCount = m.Count
		}
	}
	rebootObserved := false
	if w.rebaselinePending {
		w.rebaselinePending = false
		w.lastXNUCount = xnuCount
		w.lastColdReboot = tel.ColdRebootCount
	} else {
		if xnuCount > w.lastXNUCount && w.lastXNUCount > 0 {
			rebootObserved = true
		}
		if tel.ColdRebootCount > w.lastColdReboot {
			rebootObserved = true
		}
		w.lastXNUCount = xnuCount
		w.lastColdReboot = tel.ColdRebootCount
	}

	if rebootObserved && (w.lastRebootEventAt.IsZero() || now.Sub(w.lastRebootEventAt) >= rebootEventDebounce) {
		w.rebootEvents = append(w.rebootEvents, now)
		w.lastRebootEventAt = now
		if tel.DiskBytes > w.diskBytesAtReboots {
			w.diskBytesAtReboots = tel.DiskBytes
		}
	}

	cutoff := now.Add(-w.cfg.BootLoopWindow)
	kept := w.rebootEvents[:0]
	for _, ts := range w.rebootEvents {
		if !ts.Before(cutoff) {
			kept = append(kept, ts)
		}
	}
	w.rebootEvents = kept
	if len(w.rebootEvents) >= w.cfg.BootLoopThreshold {
		return "boot_loop_detected", fmt.Sprintf("detected %d boot/reset cycles within %v", len(w.rebootEvents), w.cfg.BootLoopWindow), true
	}

	if stage == StageInstallWait && now.Sub(w.lastActivityAt) > w.cfg.Stage3StallTimeout {
		return "stage3_stalled", fmt.Sprintf("no disk growth or visual progress for %v", w.cfg.Stage3StallTimeout), true
	}
	return "", "", false
}

// isBenignQemuAdvisory filters non-fatal WHPX warnings that contain "failed to "
// (such as nested-virt-nonfatal runtimes continuing without nested virt) so
// they never false-trip qemu_fatal_error even if surfaced in tel.QemuErrors.
func isBenignQemuAdvisory(low string) bool {
	return strings.Contains(low, "failed to enable nested virtualization") &&
		(strings.Contains(low, "going on without it") || strings.Contains(low, "continuing without nested virt"))
}
