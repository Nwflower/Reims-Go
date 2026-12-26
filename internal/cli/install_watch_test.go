package cli

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
)

func TestParseVMStartAndCreateWaitFlags(t *testing.T) {
	drv, name, wait, headless, err := parseVMStartArgs([]string{"start", "zero1"})
	if err != nil || drv != "" || name != "zero1" || wait || headless {
		t.Fatalf("plain start = (%q, %q, %v, %v, %v)", drv, name, wait, headless, err)
	}

	drv, name, wait, headless, err = parseVMStartArgs([]string{"start", "--driver", driver.BuiltinStambhaDriverID, "--wait", "zero1"})
	if err != nil || drv != driver.BuiltinStambhaDriverID || name != "zero1" || !wait || headless {
		t.Fatalf("start --driver --wait = (%q, %q, %v, %v, %v)", drv, name, wait, headless, err)
	}

	drv, name, wait, headless, err = parseVMStartArgs([]string{"start", "--wait", "zero1"})
	if err != nil || drv != "" || name != "zero1" || !wait || headless {
		t.Fatalf("start --wait = (%q, %q, %v, %v, %v)", drv, name, wait, headless, err)
	}

	cfg := &config.Config{DataRoot: t.TempDir()}
	err = vmCreate(context.Background(), cfg, i18n.EnUS, []string{"--wait", "zero1"}, false)
	if err == nil || !strings.Contains(err.Error(), "--wait requires --start") {
		t.Fatalf("vmCreate --wait without --start err = %v, want '--wait requires --start'", err)
	}
}

func TestInstallMilestonePrinterProducesExpectedLinesWithoutDuplicates(t *testing.T) {
	updates := []driver.InstallUpdate{
		{Progress: driver.InstallProgress{Stage: driver.InstallStageRestoring, PhaseKey: "booting", Step: "umask", Percent: 0}},
		{Progress: driver.InstallProgress{Stage: driver.InstallStageRestoring, PhaseKey: "booting", Step: "wait_for_storage", Percent: 0}},
		{Progress: driver.InstallProgress{Stage: driver.InstallStageRestoring, PhaseKey: "formatting", Step: "clean_nand", Percent: 23}},
		{Progress: driver.InstallProgress{Stage: driver.InstallStageRestoring, PhaseKey: "formatting", Step: "format_media", Percent: 23}},
		{Progress: driver.InstallProgress{Stage: driver.InstallStageRestoring, PhaseKey: "writing_image", Step: "restore_system_image", Percent: 54, ImageDoneMiB: 5376, ImageTotalMiB: 10752}},
		{Progress: driver.InstallProgress{Stage: driver.InstallStageRestoring, PhaseKey: "writing_image", Step: "restore_system_image", Percent: 54, ImageDoneMiB: 5376, ImageTotalMiB: 10752}},
		{Progress: driver.InstallProgress{Stage: driver.InstallStageRestoring, CompleteMarkerSeen: true, Percent: 100}},
		{Progress: driver.InstallProgress{Stage: driver.InstallStageFirstBoot, Percent: -1}},
		{Progress: driver.InstallProgress{Stage: driver.InstallStageSetupAssistant, Percent: -1, FrameReady: false}},
		{Progress: driver.InstallProgress{Stage: driver.InstallStageSetupAssistant, Percent: -1, FrameReady: true}, Done: true},
		{Progress: driver.InstallProgress{Stage: driver.InstallStageSetupAssistant, Percent: -1, FrameReady: true}, Done: true},
	}

	for _, loc := range []i18n.Locale{i18n.EnUS, i18n.ZhCN} {
		var buf bytes.Buffer
		printer := newInstallMilestonePrinter(loc, &buf)
		for _, u := range updates {
			printer.Print(u)
		}
		raw := strings.TrimSpace(buf.String())
		if raw == "" {
			t.Fatalf("%s: expected milestone output", loc)
		}
		lines := strings.Split(raw, "\n")
		if len(lines) != 7 {
			t.Fatalf("%s: got %d lines, want 7:\n%s", loc, len(lines), raw)
		}
		seen := make(map[string]bool, len(lines))
		for _, line := range lines {
			if seen[line] {
				t.Fatalf("%s: duplicate milestone line %q in:\n%s", loc, line, raw)
			}
			seen[line] = true
		}
		if !strings.HasPrefix(lines[0], "[0%] ") || !strings.Contains(lines[2], "5376 / 10752 MiB") || !strings.HasPrefix(lines[3], "[100%] ") {
			t.Fatalf("%s: unexpected restore milestone lines:\n%s", loc, raw)
		}
	}

	stockReason := "Apple's restore service refused this virtual device (restore error 53); the standard restore did not complete in the measured setup — create the VM again with development restore mode on"
	zhErr := localizeCLIInstallError(i18n.ZhCN, stockReason)
	if !strings.Contains(zhErr, "53") || strings.Contains(zhErr, "请") {
		t.Fatalf("unexpected zh stock refusal localization: %q", zhErr)
	}
}

func TestSpawnWatchInstallArguments(t *testing.T) {
	orig := spawnWatchInstallProcess
	defer func() { spawnWatchInstallProcess = orig }()

	var captured []string
	calls := 0
	spawnWatchInstallProcess = func(args []string) error {
		calls++
		captured = append([]string(nil), args...)
		return nil
	}

	// Any data root works: the spawner is replaced above, nothing is read from disk.
	const dataRoot = "test-data-root"
	if err := spawnWatchInstall(dataRoot, driver.BuiltinStambhaDriverID, "zero1", false); err != nil {
		t.Fatalf("spawnWatchInstall failed: %v", err)
	}
	want := []string{
		"--data-root", dataRoot,
		"vm", "watch-install",
		"--driver", driver.BuiltinStambhaDriverID,
		"zero1",
	}
	if calls != 1 || !slices.Equal(captured, want) {
		t.Fatalf("spawnWatchInstall args = %v (calls=%d), want %v", captured, calls, want)
	}
	if !IsCommand(captured) {
		t.Fatalf("watch-install args %v must route to CLI mode, not GUI window mode", captured)
	}
}

func TestPrintRestoreRetryNoticeAndUnfinishedLocalization(t *testing.T) {
	var out bytes.Buffer
	printRestoreRetryNotice(i18n.EnUS, driver.VMInfo{
		Name:       "zero1",
		State:      "stopped",
		DriverData: map[string]any{"restore_retry_pending": true},
	}, &out)
	got := out.String()
	if !strings.Contains(got, "the earlier restore did not finish; starting it again from the beginning") || strings.Count(got, "\n") != 1 {
		t.Fatalf("unexpected retry notice: %q", got)
	}

	out.Reset()
	printRestoreRetryNotice(i18n.EnUS, driver.VMInfo{
		Name:       "zero1",
		State:      "running",
		DriverData: map[string]any{"restore_retry_pending": true},
	}, &out)
	printRestoreRetryNotice(i18n.EnUS, driver.VMInfo{
		Name:       "zero1",
		State:      "stopped",
		DriverData: map[string]any{"install_stage": driver.InstallStageRestorePending},
	}, &out)
	if out.Len() != 0 {
		t.Fatalf("expected no retry notice for running or initial pending VM, got %q", out.String())
	}

	unfinished := "ARM macOS system restore did not finish (the process exited or was reset while writing); start the VM again to run the restore from the beginning"
	zhMsg := localizeCLIInstallError(i18n.ZhCN, unfinished)
	if !strings.Contains(zhMsg, "系统恢复未完成") || !strings.Contains(zhMsg, "从头重新恢复") {
		t.Fatalf("unexpected zh unfinished restore localization: %q", zhMsg)
	}
}
