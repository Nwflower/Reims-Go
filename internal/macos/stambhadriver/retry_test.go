package stambhadriver

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/driver"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

func TestNeedsContinuationStopsOnRecordedErrorAndRecoversOnRetry(t *testing.T) {
	t.Run("restore and install stages respect LastError", func(t *testing.T) {
		drv, dir := setupSupervisedVMFixture(t, "arm-err-gate", stambhaProfile{
			USBImage: "installer.raw",
			Disk:     "system.raw",
			Restore: &stambhaInstall{
				BootVolume:         "installed-boot",
				Started:            true,
				DevelopmentRestore: true,
			},
		})
		if cont, err := drv.NeedsContinuation("arm-err-gate"); err != nil || !cont {
			t.Fatalf("NeedsContinuation without restore error = (%v, %v), want (true, nil)", cont, err)
		}
		if auto, err := drv.NeedsAutoContinue("arm-err-gate"); err != nil || !auto {
			t.Fatalf("NeedsAutoContinue without restore error = (%v, %v), want (true, nil)", auto, err)
		}

		if err := driver.WriteVMRecord(dir, stambhaProfileName, stambhaProfile{
			USBImage: "installer.raw",
			Disk:     "system.raw",
			Restore: &stambhaInstall{
				BootVolume:         "installed-boot",
				Started:            true,
				DevelopmentRestore: true,
				LastError:          "ARM macOS restore timed out",
			},
		}); err != nil {
			t.Fatal(err)
		}
		if cont, err := drv.NeedsContinuation("arm-err-gate"); err != nil || cont {
			t.Fatalf("NeedsContinuation with restore LastError = (%v, %v), want (false, nil)", cont, err)
		}
		if auto, err := drv.NeedsAutoContinue("arm-err-gate"); err != nil || auto {
			t.Fatalf("NeedsAutoContinue with restore LastError = (%v, %v), want (false, nil)", auto, err)
		}

		if err := driver.WriteVMRecord(dir, stambhaProfileName, stambhaProfile{
			BootVolume: "installed-boot",
			Disk:       "system.raw",
			InstallState: &stambhaInstallState{
				Stage: InstallStageFirstBoot,
			},
		}); err != nil {
			t.Fatal(err)
		}
		if cont, err := drv.NeedsContinuation("arm-err-gate"); err != nil || !cont {
			t.Fatalf("NeedsContinuation without install_state error = (%v, %v), want (true, nil)", cont, err)
		}
		if auto, err := drv.NeedsAutoContinue("arm-err-gate"); err != nil || !auto {
			t.Fatalf("NeedsAutoContinue without first_boot error = (%v, %v), want (true, nil)", auto, err)
		}

		if err := driver.WriteVMRecord(dir, stambhaProfileName, stambhaProfile{
			BootVolume: "installed-boot",
			Disk:       "system.raw",
			InstallState: &stambhaInstallState{
				Stage:     InstallStageFirstBoot,
				LastError: "ARM macOS exited during first-boot graphics setup; check the serial log",
			},
		}); err != nil {
			t.Fatal(err)
		}
		if cont, err := drv.NeedsContinuation("arm-err-gate"); err != nil || cont {
			t.Fatalf("NeedsContinuation with install_state LastError = (%v, %v), want (false, nil)", cont, err)
		}
		if auto, err := drv.NeedsAutoContinue("arm-err-gate"); err != nil || auto {
			t.Fatalf("NeedsAutoContinue with install_state LastError = (%v, %v), want (false, nil)", auto, err)
		}
	})

	t.Run("first_boot retry clears LastError and restores continuation", func(t *testing.T) {
		drv, dir := setupSupervisedVMFixture(t, "arm-retry-first", stambhaProfile{
			BootVolume: "installed-boot",
			Disk:       "system.raw",
			GuestNet:   true,
			InstallState: &stambhaInstallState{
				Stage:     InstallStageFirstBoot,
				LastError: "ARM macOS first-boot setup timed out",
			},
		})
		if err := os.WriteFile(filepath.Join(dir, "serial.log"), []byte("BOOT macOS, single-user to repair the Metal plugin\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if cont, err := drv.NeedsContinuation("arm-retry-first"); err != nil || cont {
			t.Fatalf("NeedsContinuation before retry = (%v, %v), want (false, nil)", cont, err)
		}

		profile, err := readStambhaProfile(dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := preparePostRestoreBoot(dir, &profile, false); err != nil {
			t.Fatalf("preparePostRestoreBoot failed: %v", err)
		}
		saved, err := readStambhaProfile(dir)
		if err != nil {
			t.Fatal(err)
		}
		if saved.InstallState == nil || saved.InstallState.Stage != InstallStageFirstBoot || saved.InstallState.LastError != "" {
			t.Fatalf("expected cleared first_boot LastError after retry, got %+v", saved.InstallState)
		}
		if cont, err := drv.NeedsContinuation("arm-retry-first"); err != nil || !cont {
			t.Fatalf("NeedsContinuation after first_boot retry = (%v, %v), want (true, nil)", cont, err)
		}
		if auto, err := drv.NeedsAutoContinue("arm-retry-first"); err != nil || !auto {
			t.Fatalf("NeedsAutoContinue after first_boot retry = (%v, %v), want (true, nil)", auto, err)
		}
	})

	t.Run("setup_assistant retry clears LastError and restores continuation", func(t *testing.T) {
		drv, dir := setupSupervisedVMFixture(t, "arm-retry-setup", stambhaProfile{
			BootVolume: "installed-boot",
			Disk:       "system.raw",
			GuestNet:   true,
			InstallState: &stambhaInstallState{
				Stage:           InstallStageSetupAssistant,
				RepairRestarted: true,
				LastError:       "ARM macOS did not open its accelerated display window within the startup timeout",
			},
		})
		if err := os.WriteFile(filepath.Join(dir, "serial.log"), []byte("BOOT macOS (boot-volume=installed)\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if cont, err := drv.NeedsContinuation("arm-retry-setup"); err != nil || cont {
			t.Fatalf("NeedsContinuation before setup_assistant retry = (%v, %v), want (false, nil)", cont, err)
		}

		profile, err := readStambhaProfile(dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := preparePostRestoreBoot(dir, &profile, false); err != nil {
			t.Fatalf("preparePostRestoreBoot failed: %v", err)
		}
		saved, err := readStambhaProfile(dir)
		if err != nil {
			t.Fatal(err)
		}
		if saved.InstallState == nil || saved.InstallState.Stage != InstallStageSetupAssistant || saved.InstallState.LastError != "" {
			t.Fatalf("expected cleared setup_assistant LastError after retry, got %+v", saved.InstallState)
		}
		if cont, err := drv.NeedsContinuation("arm-retry-setup"); err != nil || !cont {
			t.Fatalf("NeedsContinuation after setup_assistant retry = (%v, %v), want (true, nil)", cont, err)
		}
	})
}

func TestBeginRestoreRecordsHandleSerialOffset(t *testing.T) {
	_, dir := setupSupervisedVMFixture(t, "arm-begin-offset", stambhaProfile{
		USBImage: "installer.raw",
		Disk:     "system.raw",
		Restore: &stambhaInstall{
			BootVolume:         "installed-boot",
			DevelopmentRestore: true,
		},
	})
	writer, err := os.OpenFile(filepath.Join(dir, "serial.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	payload := strings.Repeat("HOST MEMORY guest=9088M\n", 32)
	if _, err := writer.WriteString(payload); err != nil {
		t.Fatal(err)
	}

	profile, err := readStambhaProfile(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := beginRestore(dir, &profile); err != nil {
		t.Fatalf("beginRestore failed: %v", err)
	}
	if profile.Restore.LogOffset != int64(len(payload)) || !profile.Restore.Started {
		t.Fatalf("Restore after beginRestore = %+v, want LogOffset=%d and Started=true", profile.Restore, len(payload))
	}
}

func TestStartRetriesUnfinishedRestoreAndKeepsRefusalsAndPromotion(t *testing.T) {
	writeInstallMedia := func(t *testing.T, vmDir string) (installerPath, diskPath, bootDir string) {
		t.Helper()
		installDir := filepath.Join(vmDir, "install")
		bootDir = filepath.Join(installDir, "installed-boot")
		if err := os.MkdirAll(filepath.Join(bootDir, "EFI", "stela"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(bootDir, "EFI", "stela", "stela.cfg"), []byte("--system\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		installerPath = filepath.Join(installDir, "installer.raw")
		diskPath = filepath.Join(installDir, "system.raw")
		if err := os.WriteFile(installerPath, []byte("installer-media"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(diskPath, []byte("incomplete-system-disk"), 0o600); err != nil {
			t.Fatal(err)
		}
		return installerPath, diskPath, bootDir
	}

	t.Run("restore exit without marker resets and runs again on Start", func(t *testing.T) {
		drv, dir := setupSupervisedVMFixture(t, "arm-retry-unfinished", stambhaProfile{
			MemoryMiB: 16384,
			CPUs:      8,
			Display:   true,
			HostedGPU: true,
			Accel:     "tcg",
		})
		installerPath, diskPath, bootDir := writeInstallMedia(t, dir)
		if err := driver.WriteVMRecord(dir, stambhaProfileName, stambhaProfile{
			USBImage:  installerPath,
			Disk:      diskPath,
			MediaBus:  "nvme",
			MemoryMiB: 16384,
			CPUs:      8,
			Display:   true,
			HostedGPU: true,
			Accel:     "tcg",
			Restore: &stambhaInstall{
				BootVolume:         bootDir,
				Started:            true,
				DevelopmentRestore: true,
				StartedAt:          "2026-12-08T05:00:00Z",
				LastError:          errRestoreUnfinished.Error(),
			},
		}); err != nil {
			t.Fatal(err)
		}
		firstAttempt := strings.Join([]string{
			"INSTALL STAGE step=restore_system_image elapsed=248 s image=1179/10752 MiB (10%)",
			"STOP reset: Restart: apple-wdt: watchdog mechanism deadline passed: reset requested",
			"STELA RESTART code=0x15",
		}, "\n") + "\n"
		if err := os.WriteFile(filepath.Join(dir, "serial.log"), []byte(firstAttempt), 0o600); err != nil {
			t.Fatal(err)
		}

		shownBefore, err := drv.Show(context.Background(), "arm-retry-unfinished")
		if err != nil {
			t.Fatal(err)
		}
		if shownBefore.DriverData["install_error"] != errRestoreUnfinished.Error() || shownBefore.DriverData["restore_retry_pending"] != true {
			t.Fatalf("Show before retry = %+v", shownBefore.DriverData)
		}

		// StambhaDriver.Start resets the unfinished restore profile to not-started and clears
		// LastError before reaching runtime lookup (which returns ErrNoActiveRuntime in TempDir).
		_, startErr := drv.Start(context.Background(), driver.StartRequest{
			Ref: driver.NewVMRef(drv.ID(), "arm-retry-unfinished"),
		})
		if !errors.Is(startErr, rt.ErrNoActiveRuntime) {
			t.Fatalf("Start err = %v, want ErrNoActiveRuntime after resetting unfinished restore", startErr)
		}
		afterReset, err := readStambhaProfile(dir)
		if err != nil {
			t.Fatal(err)
		}
		if afterReset.Restore == nil || afterReset.Restore.Started || afterReset.Restore.LastError != "" || afterReset.Restore.UserStopped {
			t.Fatalf("expected clean not-started restore profile, got %+v", afterReset.Restore)
		}
		if afterReset.USBImage != installerPath || afterReset.BootVolume != "" {
			t.Fatalf("installer media must stay attached for retry: %+v", afterReset)
		}

		// Completing the launch path via beginRestore records the new log offset and restores continuation.
		if err := beginRestore(dir, &afterReset); err != nil {
			t.Fatal(err)
		}
		if !afterReset.Restore.Started || afterReset.Restore.LogOffset != int64(len(firstAttempt)) || afterReset.Restore.LastError != "" {
			t.Fatalf("Restore after beginRestore = %+v, want Started=true and LogOffset=%d", afterReset.Restore, len(firstAttempt))
		}
		if cont, err := drv.NeedsContinuation("arm-retry-unfinished"); err != nil || !cont {
			t.Fatalf("NeedsContinuation after retry start = (%v, %v), want (true, nil)", cont, err)
		}
		shownAfter, err := drv.Show(context.Background(), "arm-retry-unfinished")
		if err != nil {
			t.Fatal(err)
		}
		if _, hasErr := shownAfter.DriverData["install_error"]; hasErr {
			t.Fatalf("old install_error must be gone after retry start, got %+v", shownAfter.DriverData)
		}
	})

	t.Run("exit with INSTALL REFUSED keeps refusing on Start and starts nothing", func(t *testing.T) {
		drv, dir := setupSupervisedVMFixture(t, "arm-refused", stambhaProfile{
			MemoryMiB: 16384,
			CPUs:      8,
			Accel:     "tcg",
		})
		installerPath, diskPath, bootDir := writeInstallMedia(t, dir)
		if err := driver.WriteVMRecord(dir, stambhaProfileName, stambhaProfile{
			USBImage:  installerPath,
			Disk:      diskPath,
			MediaBus:  "nvme",
			MemoryMiB: 16384,
			CPUs:      8,
			Accel:     "tcg",
			Restore: &stambhaInstall{
				BootVolume:         bootDir,
				Started:            true,
				DevelopmentRestore: true,
				LastError:          "ARM macOS restore refused: INSTALL REFUSED: incompatible restore bundle",
			},
		}); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "serial.log"), []byte("INSTALL REFUSED: incompatible restore bundle\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		_, startErr := drv.Start(context.Background(), driver.StartRequest{
			Ref: driver.NewVMRef(drv.ID(), "arm-refused"),
		})
		if startErr == nil || errors.Is(startErr, errRestoreUnfinished) || errors.Is(startErr, rt.ErrNoActiveRuntime) || !strings.Contains(startErr.Error(), "INSTALL REFUSED") {
			t.Fatalf("Start after INSTALL REFUSED = %v, want refusal error", startErr)
		}
		if _, err := os.Stat(filepath.Join(dir, "stambha-process.json")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("nothing must start after refusal, stat stambha-process.json = %v", err)
		}
		saved, err := readStambhaProfile(dir)
		if err != nil {
			t.Fatal(err)
		}
		if saved.Restore == nil || !saved.Restore.Started || !strings.Contains(saved.Restore.LastError, "INSTALL REFUSED") {
			t.Fatalf("refusal state must stay sticky, got %+v", saved.Restore)
		}
	})

	t.Run("promoted VM boots installed system and never re-attaches installer", func(t *testing.T) {
		drv, dir := setupSupervisedVMFixture(t, "arm-promoted", stambhaProfile{
			MemoryMiB: 16384,
			CPUs:      8,
			Display:   true,
			HostedGPU: true,
			Accel:     "tcg",
		})
		installerPath, diskPath, bootDir := writeInstallMedia(t, dir)
		if err := driver.WriteVMRecord(dir, stambhaProfileName, stambhaProfile{
			USBImage:  installerPath,
			Disk:      diskPath,
			MediaBus:  "nvme",
			MemoryMiB: 16384,
			CPUs:      8,
			Display:   true,
			HostedGPU: true,
			Accel:     "tcg",
			Restore: &stambhaInstall{
				BootVolume:         bootDir,
				Started:            true,
				DevelopmentRestore: true,
			},
		}); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "serial.log"), []byte(developmentRestoreCompleteMarker+"\nSTELA RESTART code=0x15\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		// First Start after completion marker promotes to installed boot and detaches installer.raw.
		_, startErr := drv.Start(context.Background(), driver.StartRequest{
			Ref: driver.NewVMRef(drv.ID(), "arm-promoted"),
		})
		if !errors.Is(startErr, rt.ErrNoActiveRuntime) {
			t.Fatalf("Start on completed restore = %v, want ErrNoActiveRuntime after promotion", startErr)
		}
		promoted, err := readStambhaProfile(dir)
		if err != nil {
			t.Fatal(err)
		}
		if promoted.Restore != nil || promoted.USBImage != "" || promoted.BootVolume != bootDir || !promoted.GuestNet {
			t.Fatalf("expected promoted installed profile without installer, got %+v", promoted)
		}
		if promoted.InstallState == nil || promoted.InstallState.Stage != InstallStageFirstBoot {
			t.Fatalf("expected first_boot InstallState after promotion, got %+v", promoted.InstallState)
		}

		// Subsequent Start never re-attaches the installer even if serial.log grows without markers.
		_, secondErr := drv.Start(context.Background(), driver.StartRequest{
			Ref: driver.NewVMRef(drv.ID(), "arm-promoted"),
		})
		if !errors.Is(secondErr, rt.ErrNoActiveRuntime) {
			t.Fatalf("second Start on promoted VM = %v, want ErrNoActiveRuntime", secondErr)
		}
		afterSecond, err := readStambhaProfile(dir)
		if err != nil {
			t.Fatal(err)
		}
		if afterSecond.Restore != nil || afterSecond.USBImage != "" || afterSecond.BootVolume != bootDir {
			t.Fatalf("promoted VM must never re-attach installer: %+v", afterSecond)
		}
	})
}
