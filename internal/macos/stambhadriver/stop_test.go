package stambhadriver

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type testQMPConn struct {
	*shutdownRecorder
}

func (testQMPConn) Close() error { return nil }

func TestStopStambhaVMStages(t *testing.T) {
	const hold = "input-send-event " + `{"events":[{"data":{"down":true,"key":{"data":"ctrl","type":"qcode"}},"type":"key"},{"data":{"down":true,"key":{"data":"alt","type":"qcode"}},"type":"key"},{"data":{"down":true,"key":{"data":"meta_l","type":"qcode"}},"type":"key"}]}`
	release := strings.ReplaceAll(hold, `"down":true`, `"down":false`)

	t.Run("restore pending or started ends with quit without power sequence", func(t *testing.T) {
		for _, started := range []bool{false, true} {
			_, dir := setupSupervisedVMFixture(t, "arm-stop-restore", stambhaProfile{
				USBImage: "installer.raw",
				Disk:     "system.raw",
				Restore: &stambhaInstall{
					BootVolume:         "installed-boot",
					Started:            started,
					DevelopmentRestore: true,
				},
			})
			if started {
				if err := os.WriteFile(filepath.Join(dir, "serial.log"), []byte("INSTALL STAGE step=restore_system_image elapsed=120 s image=unknown\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			rec := &shutdownRecorder{}
			var waits []time.Duration
			killed := false
			var stderr bytes.Buffer
			err := stopStambhaVM(context.Background(), dir, "arm-stop-restore", false, &stderr, stambhaStopOps{
				pid: 4201,
				dial: func(context.Context) (stambhaQMPConn, error) {
					return testQMPConn{rec}, nil
				},
				waitExit: func(_ context.Context, timeout time.Duration) error {
					waits = append(waits, timeout)
					return nil
				},
				kill: func() error {
					killed = true
					return nil
				},
			})
			if err != nil {
				t.Fatalf("started=%v: stopStambhaVM failed: %v", started, err)
			}
			if want := []string{"quit null"}; !slices.Equal(rec.commands, want) {
				t.Fatalf("started=%v: QMP commands = %v, want %v", started, rec.commands, want)
			}
			if want := []time.Duration{stambhaQuitWait}; !slices.Equal(waits, want) {
				t.Fatalf("started=%v: wait durations = %v, want %v", started, waits, want)
			}
			if killed {
				t.Fatalf("started=%v: should not kill after clean QMP quit", started)
			}
			out := stderr.String()
			if !strings.Contains(out, "installation stopped before the restore finished; start the VM again to retry") || strings.Count(out, "\n") != 1 {
				t.Fatalf("started=%v: unexpected stderr %q", started, out)
			}
			saved, err := readStambhaProfile(dir)
			if err != nil {
				t.Fatal(err)
			}
			if saved.Restore == nil || !saved.Restore.UserStopped {
				t.Fatalf("started=%v: expected UserStopped on Restore, got %+v", started, saved.Restore)
			}
			if started {
				if compErr := completeRestore(dir, &saved); !errors.Is(compErr, errRestoreUnfinished) || saved.Restore == nil {
					t.Fatalf("stopped started restore must report errRestoreUnfinished without promoting; err=%v, restore=%+v", compErr, saved.Restore)
				}
				launchProfile, startErr := prepareStartProfile(dir, &saved)
				if startErr != nil {
					t.Fatalf("explicit retry after stop must reset cleanly, got %v", startErr)
				}
				if saved.Restore == nil || saved.Restore.Started || saved.Restore.UserStopped || saved.Restore.LastError != "" {
					t.Fatalf("expected not-started clean restore profile on retry, got %+v", saved.Restore)
				}
				if launchProfile.HostedGPU || launchProfile.Display {
					t.Fatalf("restarted restore must stay headless, got HostedGPU=%v Display=%v", launchProfile.HostedGPU, launchProfile.Display)
				}
			}
		}
	})

	t.Run("first boot ends with quit without power sequence and falls back to kill", func(t *testing.T) {
		_, dir := setupSupervisedVMFixture(t, "arm-stop-first", stambhaProfile{
			BootVolume: "installed-boot",
			Disk:       "system.raw",
			GuestNet:   true,
			InstallState: &stambhaInstallState{
				Stage: InstallStageFirstBoot,
			},
		})
		rec := &shutdownRecorder{}
		var waits []time.Duration
		killed := false
		var stderr bytes.Buffer
		err := stopStambhaVM(context.Background(), dir, "arm-stop-first", false, &stderr, stambhaStopOps{
			pid: 4202,
			dial: func(context.Context) (stambhaQMPConn, error) {
				return testQMPConn{rec}, nil
			},
			waitExit: func(_ context.Context, timeout time.Duration) error {
				waits = append(waits, timeout)
				return context.DeadlineExceeded
			},
			kill: func() error {
				killed = true
				return nil
			},
		})
		if err != nil {
			t.Fatalf("stopStambhaVM first_boot failed: %v", err)
		}
		if want := []string{"quit null"}; !slices.Equal(rec.commands, want) {
			t.Fatalf("QMP commands = %v, want %v", rec.commands, want)
		}
		if want := []time.Duration{stambhaQuitWait}; !slices.Equal(waits, want) {
			t.Fatalf("wait durations = %v, want %v", waits, want)
		}
		if !killed {
			t.Fatal("expected kill fallback when quit wait times out")
		}
		out := stderr.String()
		if !strings.Contains(out, "installation stopped during the first boot") || strings.Count(out, "\n") != 1 {
			t.Fatalf("unexpected stderr %q", out)
		}
		saved, err := readStambhaProfile(dir)
		if err != nil {
			t.Fatal(err)
		}
		if saved.InstallState == nil || !saved.InstallState.UserStopped {
			t.Fatalf("expected UserStopped on InstallState, got %+v", saved.InstallState)
		}
	})

	t.Run("setup assistant sends graceful sequence then quit", func(t *testing.T) {
		_, dir := setupSupervisedVMFixture(t, "arm-stop-setup", stambhaProfile{
			BootVolume: "installed-boot",
			Disk:       "system.raw",
			GuestNet:   true,
			InstallState: &stambhaInstallState{
				Stage:           InstallStageSetupAssistant,
				RepairRestarted: true,
			},
		})
		rec := &shutdownRecorder{}
		var waits []time.Duration
		killed := false
		var stderr bytes.Buffer
		err := stopStambhaVM(context.Background(), dir, "arm-stop-setup", false, &stderr, stambhaStopOps{
			pid: 4203,
			dial: func(context.Context) (stambhaQMPConn, error) {
				return testQMPConn{rec}, nil
			},
			waitExit: func(_ context.Context, timeout time.Duration) error {
				waits = append(waits, timeout)
				if len(waits) == 1 {
					return context.DeadlineExceeded
				}
				return nil
			},
			kill: func() error {
				killed = true
				return nil
			},
		})
		if err != nil {
			t.Fatalf("stopStambhaVM setup_assistant failed: %v", err)
		}
		if want := []string{hold, "system_powerdown null", release, "quit null"}; !slices.Equal(rec.commands, want) {
			t.Fatalf("QMP commands = %v, want %v", rec.commands, want)
		}
		if want := []time.Duration{stambhaSetupStopWait, stambhaQuitWait}; !slices.Equal(waits, want) {
			t.Fatalf("wait durations = %v, want %v", waits, want)
		}
		if killed {
			t.Fatal("should not kill when QMP quit exits within 5s")
		}
		out := stderr.String()
		if !strings.Contains(out, "macOS did not react") || !strings.Contains(out, "switched off") || strings.Count(out, "\n") != 1 {
			t.Fatalf("unexpected stderr %q", out)
		}
		saved, err := readStambhaProfile(dir)
		if err != nil {
			t.Fatal(err)
		}
		if saved.InstallState == nil || !saved.InstallState.UserStopped {
			t.Fatalf("expected UserStopped on InstallState, got %+v", saved.InstallState)
		}
	})

	t.Run("normal VM keeps 90s graceful wait without quit", func(t *testing.T) {
		_, dir := setupSupervisedVMFixture(t, "arm-stop-normal", stambhaProfile{
			BootVolume: "installed-boot",
			Disk:       "system.raw",
			GuestNet:   true,
		})
		rec := &shutdownRecorder{}
		var waits []time.Duration
		killed := false
		var stderr bytes.Buffer
		err := stopStambhaVM(context.Background(), dir, "arm-stop-normal", false, &stderr, stambhaStopOps{
			pid: 4204,
			dial: func(context.Context) (stambhaQMPConn, error) {
				return testQMPConn{rec}, nil
			},
			waitExit: func(_ context.Context, timeout time.Duration) error {
				waits = append(waits, timeout)
				return context.DeadlineExceeded
			},
			kill: func() error {
				killed = true
				return nil
			},
		})
		if err == nil || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "macOS did not finish shutting down") {
			t.Fatalf("normal stop err = %v, want graceful shutdown timeout error", err)
		}
		if want := []string{hold, "system_powerdown null", release}; !slices.Equal(rec.commands, want) {
			t.Fatalf("QMP commands = %v, want %v (no quit)", rec.commands, want)
		}
		if want := []time.Duration{stambhaNormalStopWait}; !slices.Equal(waits, want) {
			t.Fatalf("wait durations = %v, want %v", waits, want)
		}
		if killed || stderr.Len() != 0 {
			t.Fatalf("killed=%v, stderr=%q; want no kill and empty stderr", killed, stderr.String())
		}
	})
}
