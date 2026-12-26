package stambhadriver

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
)

func TestParseInstallSerialRestoreProgressAndImageGap(t *testing.T) {
	logSample := strings.Join([]string{
		"\x1b[2J\x1b[001;001HBdsDxe: starting Boot0002",
		"HOST MEMORY free=15322M heap=4320M code=1168M window=1152M kept=220M pool=746M guest=9088M gpu=0M",
		"INSTALL STAGE step=format_media elapsed=25 s image=unknown",
		"GUEST| restore-step-user-progress = 23",
	}, "\r\n") + "\r\n"

	prog, err := ParseInstallSerial(strings.NewReader(logSample), true, true, InstallStageRestoring)
	if err != nil {
		t.Fatal(err)
	}
	if prog.GuestMemMiB != 9088 || prog.PhaseKey != "formatting" || prog.Percent != 23 || prog.CompleteMarkerSeen {
		t.Fatalf("unexpected formatting progress: %+v", prog)
	}
	if prog.Summary.ZhCN == "" || prog.Summary.EnUS == "" {
		t.Fatalf("missing localized summary: %+v", prog.Summary)
	}

	// Active image write advances above 24%, and 100% image write before sealing caps below 100%.
	midSample := logSample + strings.Join([]string{
		"GUEST| restore-step-user-progress = 24",
		"INSTALL STAGE step=update_ean elapsed=118 s image=5376/10752 MiB (50%)",
	}, "\r\n") + "\r\n"
	midProg, err := ParseInstallSerial(strings.NewReader(midSample), true, true, InstallStageRestoring)
	if err != nil {
		t.Fatal(err)
	}
	if midProg.ImageDoneMiB != 5376 || midProg.ImageTotalMiB != 10752 || midProg.PhaseKey != "writing_image" {
		t.Fatalf("unexpected image progress: %+v", midProg)
	}
	if midProg.Percent <= 24 || midProg.Percent >= 87 {
		t.Fatalf("expected interpolated image percent in (24,87), got %d", midProg.Percent)
	}

	sealingSample := midSample + strings.Join([]string{
		"INSTALL STAGE step=create_protected_filesystems elapsed=935 s image=10752/10752 MiB (100%)",
		"GUEST| restore-step-user-progress = 100",
		"STEP DETAIL installer: cleanup release | 2845128981 blocks executed, 1594590/s ms=1331 unlogged_like_it=6",
	}, "\r\n") + "\r\n"
	sealProg, err := ParseInstallSerial(strings.NewReader(sealingSample), true, true, InstallStageRestoring)
	if err != nil {
		t.Fatal(err)
	}
	if sealProg.CompleteMarkerSeen || sealProg.Percent != 99 {
		t.Fatalf("percent before completion marker = %d (complete=%v), want 99", sealProg.Percent, sealProg.CompleteMarkerSeen)
	}

	doneSample := sealingSample + developmentRestoreCompleteMarker + "\r\nSTELA RESTART code=0x15\r\n"
	doneProg, err := ParseInstallSerial(strings.NewReader(doneSample), true, true, InstallStageRestoring)
	if err != nil {
		t.Fatal(err)
	}
	if !doneProg.CompleteMarkerSeen || doneProg.Percent != 100 || !doneProg.RestartCode15 || doneProg.FailureReason != "" {
		t.Fatalf("unexpected completed restore progress: %+v", doneProg)
	}
}

func setupSupervisedVMFixture(t *testing.T, name string, profile stambhaProfile) (*StambhaDriver, string) {
	t.Helper()
	dataRoot := t.TempDir()
	drv := NewStambhaDriver(func() config.Config { return config.Config{DataRoot: dataRoot} }, driver.ConsoleFrameImages{})
	dir, err := drv.directory(name)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := driver.WriteOwnerDriver(dir, drv.ID()); err != nil {
		t.Fatal(err)
	}
	if err := driver.WriteVMRecord(dir, stambhaProfileName, profile); err != nil {
		t.Fatal(err)
	}
	return drv, dir
}

func TestInstallPhaseRequiresEvidence(t *testing.T) {
	// Manual RAW / boot-volume VMs have no IPSW install evidence and must stay unknown.
	rawProfile := stambhaProfile{Disk: "system.raw", BootVolume: "boot"}
	rawDrv, rawDir := setupSupervisedVMFixture(t, "arm-raw", rawProfile)
	if phase, err := rawDrv.Phase(t.Context(), "arm-raw"); err != nil || phase != "" {
		t.Fatalf("manual boot VM phase = %q, %v, want empty", phase, err)
	}
	if phase, ready, _ := inspectStambhaInstallState(rawDir, rawProfile, true); phase != "" || ready != nil {
		t.Fatalf("manual running VM phase = %q, ready = %v, want empty/nil", phase, ready)
	}

	// Completed IPSW-installed VMs clear Restore and InstallState to nil while
	// retaining GuestNet=true with no attached installer USB image.
	profile := stambhaProfile{Disk: "system.raw", BootVolume: "installed-boot", GuestNet: true}
	drv, dir := setupSupervisedVMFixture(t, "arm", profile)
	log := filepath.Join(dir, "serial.log")
	if err := os.WriteFile(log, []byte("RGFX: newUserClient from Finder[123]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if phase, err := drv.Phase(t.Context(), "arm"); err != nil || phase != driver.PhaseNormal {
		t.Fatalf("completed VM phase = %q, %v, want %q", phase, err, driver.PhaseNormal)
	}
	if phase, ready, _ := inspectStambhaInstallState(dir, profile, true); phase != driver.PhaseNormal || ready == nil || !*ready {
		t.Fatalf("completed running VM phase = %q, ready = %v", phase, ready)
	}
	// Re-attaching a USB image on an installed VM invalidates ready-by-completed-restore.
	withUSB := profile
	withUSB.USBImage = "recovery.raw"
	if phase, ready, _ := inspectStambhaInstallState(dir, withUSB, true); phase != "" || ready != nil {
		t.Fatalf("installed VM with USB image phase = %q, ready = %v, want empty/nil", phase, ready)
	}
	for _, tc := range []struct{ stage, want string }{
		{"unexpected", ""},
		{InstallStageReady, driver.PhaseNormal},
		{InstallStageSetupAssistant, driver.PhaseNormal},
	} {
		profile.InstallState = &stambhaInstallState{Stage: tc.stage}
		if phase, _, _ := inspectStambhaInstallState(dir, profile, true); phase != tc.want {
			t.Fatalf("stage %q phase = %q, want %q", tc.stage, phase, tc.want)
		}
	}
	if err := os.WriteFile(log, []byte("ReimsGraphics: present 1 shown, status 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	phase, ready, _ := inspectStambhaInstallState(dir, profile, true)
	if phase != driver.PhaseInstaller || ready == nil || !*ready {
		t.Fatalf("visible setup phase = %q, ready = %v", phase, ready)
	}
}

func TestSuperviseInstallContinuesRestoreAndBundleRepairToSetupAssistant(t *testing.T) {
	drv, dir := setupSupervisedVMFixture(t, "arm-zero", stambhaProfile{
		USBImage:  "installer.raw",
		Disk:      "system.raw",
		MemoryMiB: 16384,
		CPUs:      8,
		Display:   true,
		HostedGPU: true,
		Restore: &stambhaInstall{
			BootVolume:         "installed-boot",
			Started:            true,
			DevelopmentRestore: true,
		},
	})
	serialPath := filepath.Join(dir, "serial.log")
	if err := os.WriteFile(serialPath, []byte(
		"INSTALL STAGE step=restore_system_image elapsed=50 s image=unknown\n"+
			developmentRestoreCompleteMarker+"\n"+
			"STELA RESTART code=0x15\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}

	currentPID := 0
	starts := 0
	appendSerial := func(text string) {
		f, err := os.OpenFile(serialPath, os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteString(text); err != nil {
			t.Fatal(err)
		}
	}

	err := drv.SuperviseInstall(context.Background(), "arm-zero", SuperviseOptions{
		StopAtFrameReady: true,
		PollInterval:     5 * time.Millisecond,
		LivePID: func(string) (int, error) {
			return currentPID, nil
		},
		StartNext: func(context.Context) error {
			starts++
			saved, err := readStambhaProfile(dir)
			if err != nil {
				return err
			}
			// Simulate StambhaDriver.Start updating post-restore boot offsets.
			if err := preparePostRestoreBoot(dir, &saved, false); err != nil {
				return err
			}
			switch starts {
			case 1:
				if saved.Restore != nil || saved.USBImage != "" || saved.BootVolume != "installed-boot" || !saved.GuestNet {
					t.Fatalf("installer was not detached before boot #2: %+v", saved)
				}
				if saved.InstallState == nil || saved.InstallState.Stage != InstallStageFirstBoot {
					t.Fatalf("expected first_boot stage, got %+v", saved.InstallState)
				}
				// Boot #2 writes bundle repair marker and exits immediately.
				appendSerial("BOOT macOS, single-user to repair the Metal plugin\nBUNDLE REPAIR directories created; restarting\nSTELA RESTART code=0x15\n")
				currentPID = 0
			case 2:
				if saved.InstallState == nil || saved.InstallState.Stage != InstallStageSetupAssistant || !saved.InstallState.RepairRestarted {
					t.Fatalf("expected setup_assistant stage on boot #3, got %+v", saved.InstallState)
				}
				currentPID = 3003
				appendSerial("BOOT macOS (boot-volume=installed)\nHOST MEMORY free=15826M guest=9524M\nGUEST| RGFX: newUserClient type=5 from Language Chooser[288]\nGUEST| ReimsGraphics: present 81 shown, status 0 at 1661145059\n")
			default:
				t.Fatalf("unexpected extra automatic start #%d", starts)
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("SuperviseInstall failed: %v", err)
	}
	if starts != 2 || currentPID != 3003 {
		t.Fatalf("starts = %d, pid = %d; want 2 starts and running pid 3003", starts, currentPID)
	}

	// Once the user finishes Setup Assistant and Finder connects, InstallState clears.
	appendSerial("GUEST| RGFX: newUserClient type=5 from Finder[1690]\n")
	if err := drv.SuperviseInstall(context.Background(), "arm-zero", SuperviseOptions{
		PollInterval: 5 * time.Millisecond,
		LivePID:      func(string) (int, error) { return currentPID, nil },
	}); err != nil {
		t.Fatalf("SuperviseInstall to desktop failed: %v", err)
	}
	readyProfile, err := readStambhaProfile(dir)
	if err != nil {
		t.Fatal(err)
	}
	if readyProfile.InstallState != nil || readyProfile.Restore != nil || readyProfile.USBImage != "" {
		t.Fatalf("expected clean ready profile, got %+v", readyProfile)
	}
}

func TestSuperviseInstallStopsOnFailuresAndNeverRestartsInstaller(t *testing.T) {
	cases := []struct {
		name       string
		devRestore bool
		runningPID int
		logText    string
		timeout    time.Duration
		wantSubstr string
		wantKilled bool
	}{
		{
			name:       "stela fatal",
			devRestore: true,
			runningPID: 101,
			logText:    "STELA FATAL: unhandled guest exception\n",
			wantSubstr: "STELA FATAL",
			wantKilled: true,
		},
		{
			name:       "install refused",
			devRestore: true,
			runningPID: 102,
			logText:    "INSTALL REFUSED: incompatible restore bundle\n",
			wantSubstr: "INSTALL REFUSED",
			wantKilled: true,
		},
		{
			name:       "stock fdr denied",
			devRestore: false,
			runningPID: 103,
			logText:    "GUEST| DeviceAuth get SCRT failed\n",
			wantSubstr: "FDR DeviceAuth",
			wantKilled: true,
		},
		{
			name:       "restore exited without marker",
			devRestore: true,
			runningPID: 0,
			logText:    "INSTALL STAGE step=format_media elapsed=25 s image=unknown\n",
			wantSubstr: "did not finish",
			wantKilled: false,
		},
		{
			name:       "restore timeout",
			devRestore: true,
			runningPID: 105,
			logText:    "INSTALL STAGE step=restore_system_image elapsed=50 s image=unknown\n",
			timeout:    15 * time.Millisecond,
			wantSubstr: "timed out",
			wantKilled: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			drv, dir := setupSupervisedVMFixture(t, "arm-fail", stambhaProfile{
				USBImage: "installer.raw",
				Disk:     "system.raw",
				Restore: &stambhaInstall{
					BootVolume:         "installed-boot",
					Started:            true,
					DevelopmentRestore: tc.devRestore,
				},
			})
			if err := os.WriteFile(filepath.Join(dir, "serial.log"), []byte(tc.logText), 0o600); err != nil {
				t.Fatal(err)
			}
			pid := tc.runningPID
			killed := false
			starts := 0
			now := time.Now()
			ticks := 0
			err := drv.SuperviseInstall(context.Background(), "arm-fail", SuperviseOptions{
				PollInterval:   5 * time.Millisecond,
				RestoreTimeout: tc.timeout,
				LivePID:        func(string) (int, error) { return pid, nil },
				KillProcess: func(string) error {
					killed = true
					pid = 0
					return nil
				},
				StartNext: func(context.Context) error {
					starts++
					return nil
				},
				Now: func() time.Time {
					ticks++
					return now.Add(time.Duration(ticks) * 20 * time.Millisecond)
				},
			})
			if err == nil || !strings.Contains(err.Error(), tc.wantSubstr) {
				t.Fatalf("error = %v, want substring %q", err, tc.wantSubstr)
			}
			if tc.name == "restore exited without marker" && !errors.Is(err, errRestoreUnfinished) {
				t.Fatalf("expected errRestoreUnfinished, got %T: %v", err, err)
			}
			if tc.name != "restore exited without marker" && errors.Is(err, errRestoreUnfinished) {
				t.Fatalf("refusal/fatal/timeout %q must not match errRestoreUnfinished: %v", tc.name, err)
			}
			if starts != 0 {
				t.Fatalf("must never restart after failure, got %d starts", starts)
			}
			if killed != tc.wantKilled {
				t.Fatalf("killed = %v, want %v", killed, tc.wantKilled)
			}
			saved, rerr := readStambhaProfile(dir)
			if rerr != nil {
				t.Fatal(rerr)
			}
			if saved.Restore == nil || !strings.Contains(saved.Restore.LastError, tc.wantSubstr) {
				t.Fatalf("expected persisted LastError containing %q, got %+v", tc.wantSubstr, saved.Restore)
			}
		})
	}
}

func TestSuperviseInstallWatchdogResetAndBetweenStepRecovery(t *testing.T) {
	drv, dir := setupSupervisedVMFixture(t, "arm-wdt", stambhaProfile{
		BootVolume: "installed-boot",
		Disk:       "system.raw",
		GuestNet:   true,
		InstallState: &stambhaInstallState{
			Stage:           InstallStageSetupAssistant,
			RepairRestarted: true,
		},
	})
	if err := os.WriteFile(filepath.Join(dir, "serial.log"), []byte(
		"BOOT macOS (boot-volume=installed)\n"+
			"GUEST| ReimsGraphics: present 81 shown, status 0\n"+
			"STOP reset: Restart: apple-wdt: watchdog mechanism deadline passed: reset requested\n"+
			"STELA RESTART code=0x15\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	starts := 0
	err := drv.SuperviseInstall(context.Background(), "arm-wdt", SuperviseOptions{
		PollInterval: 5 * time.Millisecond,
		LivePID:      func(string) (int, error) { return 0, nil },
		StartNext: func(context.Context) error {
			starts++
			return nil
		},
	})
	if err != nil {
		t.Fatalf("watchdog exit should settle cleanly without error, got %v", err)
	}
	if starts != 0 {
		t.Fatalf("watchdog reset must not auto-restart unattended VM, got %d starts", starts)
	}
	saved, err := readStambhaProfile(dir)
	if err != nil {
		t.Fatal(err)
	}
	if saved.InstallState == nil || saved.InstallState.LastNotice != "watchdog_reset" {
		t.Fatalf("expected watchdog_reset notice, got %+v", saved.InstallState)
	}

	// Simulate client crash after first_boot bundle-repair exit: preparePostRestoreBoot recovers to setup_assistant.
	crashProfile := stambhaProfile{
		BootVolume: "installed-boot",
		Disk:       "system.raw",
		GuestNet:   true,
		InstallState: &stambhaInstallState{
			Stage: InstallStageFirstBoot,
		},
	}
	if err := os.WriteFile(filepath.Join(dir, "serial.log"), []byte(
		"BOOT macOS, single-user to repair the Metal plugin\n"+
			"BUNDLE REPAIR directories created; restarting\n"+
			"STELA RESTART code=0x15\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := preparePostRestoreBoot(dir, &crashProfile, false); err != nil {
		t.Fatal(err)
	}
	if crashProfile.InstallState == nil || crashProfile.InstallState.Stage != InstallStageSetupAssistant || !crashProfile.InstallState.RepairRestarted {
		t.Fatalf("expected recovery into setup_assistant, got %+v", crashProfile.InstallState)
	}
}

func TestSuperviseInstallSilenceTimeoutAndLongRunningActiveRestore(t *testing.T) {
	t.Run("silent serial log fails and kills restore", func(t *testing.T) {
		base := time.Date(2026, 12, 8, 4, 0, 0, 0, time.UTC)
		drv, dir := setupSupervisedVMFixture(t, "arm-silent", stambhaProfile{
			USBImage: "installer.raw",
			Disk:     "system.raw",
			Restore: &stambhaInstall{
				BootVolume:         "installed-boot",
				Started:            true,
				DevelopmentRestore: true,
				StartedAt:          base.Format(time.RFC3339),
			},
		})
		if err := os.WriteFile(filepath.Join(dir, "serial.log"), []byte(
			"INSTALL STAGE step=restore_system_image elapsed=120 s image=1024/10752 MiB (9%)\n",
		), 0o600); err != nil {
			t.Fatal(err)
		}
		pid := 4100
		killed := false
		cur := base
		err := drv.SuperviseInstall(context.Background(), "arm-silent", SuperviseOptions{
			PollInterval: 5 * time.Millisecond,
			LivePID: func(string) (int, error) {
				cur = cur.Add(7 * time.Minute)
				return pid, nil
			},
			KillProcess: func(string) error {
				killed = true
				pid = 0
				return nil
			},
			Now: func() time.Time { return cur },
		})
		if err == nil || !strings.Contains(err.Error(), "restoring") || !strings.Contains(err.Error(), "serial log silent for 20 minutes") {
			t.Fatalf("error = %v, want restoring stage silence message", err)
		}
		if !killed {
			t.Fatal("expected silent restore process to be killed")
		}
	})

	t.Run("restore older than half of cap that keeps writing is not stopped", func(t *testing.T) {
		startedAt := time.Date(2026, 12, 8, 1, 0, 0, 0, time.UTC)
		cur := startedAt.Add(2*time.Hour + 30*time.Minute) // > half of 4h DefaultRestoreTimeout
		drv, dir := setupSupervisedVMFixture(t, "arm-hdd", stambhaProfile{
			USBImage:  "installer.raw",
			Disk:      "system.raw",
			MemoryMiB: 16384,
			CPUs:      8,
			Display:   true,
			HostedGPU: true,
			Restore: &stambhaInstall{
				BootVolume:         "installed-boot",
				Started:            true,
				DevelopmentRestore: true,
				StartedAt:          startedAt.Format(time.RFC3339),
			},
		})
		serialPath := filepath.Join(dir, "serial.log")
		if err := os.WriteFile(serialPath, []byte(
			"INSTALL STAGE step=restore_system_image elapsed=9000 s image=5000/10752 MiB (46%)\n",
		), 0o600); err != nil {
			t.Fatal(err)
		}
		appendSerial := func(text string) {
			f, err := os.OpenFile(serialPath, os.O_WRONLY|os.O_APPEND, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if _, err := f.WriteString(text); err != nil {
				t.Fatal(err)
			}
		}

		pid := 5100
		polls := 0
		killed := false
		starts := 0
		err := drv.SuperviseInstall(context.Background(), "arm-hdd", SuperviseOptions{
			StopAtFirstFrame: true,
			PollInterval:     5 * time.Millisecond,
			LivePID: func(string) (int, error) {
				if pid == 5100 {
					polls++
					cur = cur.Add(10 * time.Minute)
					if polls < 4 {
						appendSerial("INSTALL STAGE step=restore_system_image elapsed=9600 s image=7000/10752 MiB (65%)\n")
						return pid, nil
					}
					appendSerial("DEVELOPMENT INSTALL ledger=Dict({\"AMRError\": Integer(0)})\n" +
						developmentRestoreCompleteMarker + "\nSTELA RESTART code=0x15\n")
					pid = 0
					return 0, nil
				}
				return pid, nil
			},
			KillProcess: func(string) error {
				killed = true
				return nil
			},
			StartNext: func(context.Context) error {
				starts++
				saved, err := readStambhaProfile(dir)
				if err != nil {
					return err
				}
				if err := preparePostRestoreBoot(dir, &saved, false); err != nil {
					return err
				}
				if starts == 1 {
					appendSerial("BOOT macOS, single-user to repair the Metal plugin\nBUNDLE REPAIR directories created; restarting\nSTELA RESTART code=0x15\n")
					pid = 0
				} else {
					pid = 5103
					appendSerial("BOOT macOS (boot-volume=installed)\nGUEST| ReimsGraphics: present 1 shown, status 0\n")
				}
				return nil
			},
			Now: func() time.Time { return cur },
		})
		if err != nil {
			t.Fatalf("active long restore should finish cleanly, got %v", err)
		}
		if killed {
			t.Fatal("active long restore must not be killed")
		}
		if starts != 2 || pid != 5103 {
			t.Fatalf("starts = %d, pid = %d; want 2 starts and running pid 5103", starts, pid)
		}
	})
}

func TestStockRestoreMeasuredRefusalMessage(t *testing.T) {
	measuredLog := strings.Join([]string{
		`GUEST| [07:14:00.0304-GMT]{5>7} CHECKPOINT FAILURE:(FAILURE:53) (null):[0x0634] fdr_recover D(AMFDRDataHTTPLoadPersistent failed)`,
		`INSTALL ledger=Dict({"AMRError": Integer(53), "Checkpoint Stats": Dict({})})`,
		`INSTALL REFUSED Refused { reason: Refusal(device final status is failure), request: Dict({"AMRError": Integer(53)}) }`,
		`STELA FATAL the install failed: device final status is failure`,
	}, "\n") + "\n"

	want := "Apple's restore service refused this virtual device (restore error 53); the standard restore did not complete in the measured setup — create the VM again with development restore mode on"

	prog, err := ParseInstallSerial(strings.NewReader(measuredLog), true, false, InstallStageRestoring)
	if err != nil {
		t.Fatal(err)
	}
	if prog.FailureReason != want {
		t.Fatalf("ParseInstallSerial FailureReason = %q, want %q", prog.FailureReason, want)
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "serial.log"), []byte(measuredLog), 0o600); err != nil {
		t.Fatal(err)
	}
	profile := stambhaProfile{
		USBImage: "installer.raw",
		Restore:  &stambhaInstall{BootVolume: "installed-boot", Started: true},
	}
	compErr := completeRestore(dir, &profile)
	if compErr == nil || compErr.Error() != want {
		t.Fatalf("completeRestore err = %v, want %q", compErr, want)
	}
}
