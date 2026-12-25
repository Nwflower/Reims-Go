package runner

import (
	"context"
	"encoding/json"
	"errors"
	"image"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Nwflower/reims-go/internal/macos/autoinstall/rules"
	"github.com/Nwflower/reims-go/internal/macos/autoinstall/vision"
	"github.com/Nwflower/reims-go/pkg/pluginsdk"
)

func TestWatchdogCatchesBootLoopAndQemuFatal(t *testing.T) {
	t0 := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	wd := NewWatchdog(defaultWatchdogConfig(), t0)

	// 1. Three cold-reboot cycles within 5 minutes trigger boot_loop_detected.
	for i := 1; i <= 3; i++ {
		reason, _, tripped := wd.Check(t0.Add(time.Duration(i)*time.Minute), pluginsdk.VMTelemetry{ColdRebootCount: i}, StageInstallWait, false)
		if i < 3 && tripped {
			t.Fatalf("tripped too early at cycle %d", i)
		}
		if i == 3 && (!tripped || reason != "boot_loop_detected") {
			t.Fatalf("expected boot_loop_detected on 3rd cycle, got tripped=%v reason=%q", tripped, reason)
		}
	}

	// 2. Fatal QEMU error trips immediately.
	wd2 := NewWatchdog(defaultWatchdogConfig(), t0)
	if reason, _, tripped := wd2.Check(t0.Add(10*time.Second), pluginsdk.VMTelemetry{
		QemuErrors: []string{"fatal: WHPX partition failed"},
	}, StageInstallWait, false); !tripped || reason != "qemu_fatal_error" {
		t.Fatalf("expected qemu_fatal_error, got tripped=%v reason=%q", tripped, reason)
	}

	// 2b. Non-fatal WHPX nested-virt advisories must NOT false-trip qemu_fatal_error,
	// while a hard failure without the continuation suffix must still trip.
	wdNested := NewWatchdog(defaultWatchdogConfig(), t0)
	if reason, detail, tripped := wdNested.Check(t0.Add(10*time.Second), pluginsdk.VMTelemetry{
		QemuErrors: []string{
			"2026-12-13T09:21:10.050439Z qemu-system-x86_64.exe: -accel whpx: warning: WHPX: Failed to enable nested virtualization, hr=80370302: going on without it",
			"qemu-system-x86_64.exe: -accel whpx: warning: WHPX: Failed to enable nested virtualization, hr=80370302; continuing without nested virt",
		},
	}, StageBootRecovery, false); tripped {
		t.Fatalf("non-fatal WHPX nested-virt advisory must not trip watchdog, got reason=%q detail=%q", reason, detail)
	}
	if reason, _, tripped := wdNested.Check(t0.Add(15*time.Second), pluginsdk.VMTelemetry{
		QemuErrors: []string{
			"qemu-system-x86_64.exe: -accel whpx: WHPX: Failed to enable nested virtualization, hr=80370302",
		},
	}, StageBootRecovery, false); !tripped || reason != "qemu_fatal_error" {
		t.Fatalf("fatal WHPX nested-virt error must still trip qemu_fatal_error, got tripped=%v reason=%q", tripped, reason)
	}

	// 3. Stage 3 zero disk growth + frozen screen > 15m trips stage3_stalled.
	wd3 := NewWatchdog(defaultWatchdogConfig(), t0)
	if reason, _, tripped := wd3.Check(t0.Add(16*time.Minute), pluginsdk.VMTelemetry{DiskBytes: 1 << 30, CPUPercent: 0.5}, StageInstallWait, false); !tripped || reason != "stage3_stalled" {
		t.Fatalf("expected stage3_stalled, got tripped=%v reason=%q", tripped, reason)
	}
}

func TestValidateConfigRejectsNonASCIIAndMissingSLA(t *testing.T) {
	bad := RunConfig{VM: "macos:dev", FullName: "中文名", AccountName: "dev", GuestLang: "zh-Hans:0", SLAAccepted: true}
	if err := ValidateConfig(&bad); err == nil {
		t.Fatal("non-ASCII full_name must be rejected")
	}
	noSLA := RunConfig{VM: "macos:dev", FullName: "Dev", AccountName: "dev", GuestLang: "zh-Hans:0", SLAAccepted: false}
	if err := ValidateConfig(&noSLA); err == nil {
		t.Fatal("SLAAccepted=false must be rejected")
	}
	badLayout := RunConfig{VM: "macos:dev", FullName: "Dev", AccountName: "dev", GuestLang: "zh-Hans:1", SLAAccepted: true}
	if err := ValidateConfig(&badLayout); err == nil {
		t.Fatal("non-:0 GuestLang must be rejected")
	}
	recOnly := RunConfig{VM: "macos:dev", Mode: ModeRecoveryOnly, GuestLang: "zh-Hans:0", SLAAccepted: true}
	if err := ValidateConfig(&recOnly); err != nil {
		t.Fatalf("recovery_only without account credentials must validate, got %v", err)
	}
	recOnlyNoSLA := RunConfig{VM: "macos:dev", Mode: ModeRecoveryOnly, GuestLang: "zh-Hans:0", SLAAccepted: false}
	if err := ValidateConfig(&recOnlyNoSLA); err == nil {
		t.Fatal("recovery_only with SLAAccepted=false must still be rejected")
	}
	_ = filepath.Clean(".")
}

func TestUserHUDPauseAndResumeFlow(t *testing.T) {
	dataDir := t.TempDir()
	eng, err := rules.LoadEngine(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	vmKey := "builtin.driver.reims-macos::hud-pause"
	cfg := RunConfig{
		VM:          vmKey,
		Mode:        ModeRecoveryOnly,
		GuestLang:   "zh-Hans:0",
		SLAAccepted: true,
	}
	if err := saveCheckpoint(dataDir, Checkpoint{
		Version:           1,
		VM:                vmKey,
		Stage:             StageSetupAssistant,
		Status:            StatusRunning,
		FinishInstallDone: true,
		Config:            cfg,
		StartedAt:         time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	mh := &mockHost{
		telemetry: pluginsdk.VMTelemetry{State: "running", Phase: "normal"},
		screens: []mockScreen{
			{rois: map[string]vision.ROIScan{"title_band": scanText("选择国家或地区", image.Rect(300, 120, 900, 180))}},
		},
	}

	r, err := New(mh, &mockLocator{host: mh}, eng, dataDir, cfg, Options{DisableSleep: true})
	if err != nil {
		t.Fatal(err)
	}
	r.PauseByUser("user_paused")
	// Force the interleaving where preflight reports progress after Pause.
	r.setState(context.Background(), "", StatusRunning, "preflight", "")
	if st := r.Status(); st.Status != StatusPausedForUser || st.PauseReason != "user_paused" {
		t.Fatalf("expected immediate paused_for_user status, got %+v", st)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r.Start(ctx)
	time.Sleep(30 * time.Millisecond)
	if st := r.Status(); st.Status != StatusPausedForUser {
		t.Fatalf("runner should remain paused until Resume(), got %+v", st)
	}
	r.Resume()
	r.Wait()
	if st := r.Status(); st.Status != StatusCompleted {
		t.Fatalf("expected completion after Resume(), got %+v", st)
	}
}

func TestMarkCheckpointStoppedClearsStaleRunningState(t *testing.T) {
	dataDir := t.TempDir()
	vmKey := "builtin.driver.reims-macos::stale-run"
	if err := saveCheckpoint(dataDir, Checkpoint{
		Version: 1,
		VM:      vmKey,
		Stage:   StageInstallWait,
		Status:  StatusRunning,
		Config:  RunConfig{VM: vmKey, Mode: ModeRecoveryOnly, GuestLang: "zh-Hans:0", SLAAccepted: true},
	}); err != nil {
		t.Fatal(err)
	}
	if err := MarkCheckpointStopped(dataDir, vmKey, "Stopped by user"); err != nil {
		t.Fatal(err)
	}
	cp, ok := LoadCheckpoint(dataDir, vmKey)
	if !ok || cp.Status != StatusStopped {
		t.Fatalf("expected StatusStopped on disk, got ok=%v cp=%+v", ok, cp)
	}
}

func TestWatchdogDeduplicatesRebootsAndAllowsHealthyInstallGrowth(t *testing.T) {
	t0 := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	wd := NewWatchdog(defaultWatchdogConfig(), t0)

	// 1. Same reboot incrementing both serial:xnu and ColdRebootCount within debounce counts once.
	_, _, tripped := wd.Check(t0, pluginsdk.VMTelemetry{
		BootMilestones: []pluginsdk.TelemetryMilestone{{Key: "serial:xnu", Count: 1}},
	}, StageInstallWait, false)
	if tripped {
		t.Fatal("initial check must not trip")
	}
	for _, benign := range []string{
		"Failed to load plugin: 'libdecor-gtk.so'",
		"libdecor-gtk-WARNING: Failed to initialize gtk",
	} {
		if reason, _, bad := wd.Check(t0, pluginsdk.VMTelemetry{QemuErrors: []string{benign}}, StageInstallWait, false); bad {
			t.Fatalf("benign libdecor line %q tripped watchdog: %s", benign, reason)
		}
	}
	_, _, tripped = wd.Check(t0.Add(30*time.Second), pluginsdk.VMTelemetry{
		ColdRebootCount: 1,
		BootMilestones:  []pluginsdk.TelemetryMilestone{{Key: "serial:xnu", Count: 2}},
	}, StageInstallWait, false)
	if tripped {
		t.Fatal("single reboot with both cold reboot and serial:xnu must not trip")
	}
	// Another serial:xnu bump 5s later (same boot) must also be debounced.
	_, _, tripped = wd.Check(t0.Add(35*time.Second), pluginsdk.VMTelemetry{
		ColdRebootCount: 1,
		BootMilestones:  []pluginsdk.TelemetryMilestone{{Key: "serial:xnu", Count: 3}},
	}, StageInstallWait, false)
	if tripped || len(wd.rebootEvents) != 1 {
		t.Fatalf("expected 1 debounced reboot event, got tripped=%v events=%d", tripped, len(wd.rebootEvents))
	}

	// 2. Normal macOS installation reboots accompanied by >= 32 MiB disk growth never false-trip.
	wdInstall := NewWatchdog(defaultWatchdogConfig(), t0)
	var disk int64 = 1 << 30
	for i := 1; i <= 4; i++ {
		disk += 256 << 20 // +256 MiB written between install stages
		reason, detail, tripped := wdInstall.Check(t0.Add(time.Duration(i)*time.Minute), pluginsdk.VMTelemetry{
			ColdRebootCount: i,
			DiskBytes:       disk,
			DiskDeltaBytes:  256 << 20,
		}, StageInstallWait, true)
		if tripped {
			t.Fatalf("healthy install reboot %d falsely tripped watchdog: %s (%s)", i, reason, detail)
		}
	}

	// 3. ResetAfterResume and ResetRebootWindow clear prior reboot history cleanly.
	wdReset := NewWatchdog(defaultWatchdogConfig(), t0)
	for i := 1; i <= 3; i++ {
		wdReset.Check(t0.Add(time.Duration(i)*time.Minute), pluginsdk.VMTelemetry{ColdRebootCount: i}, StageInstallWait, false)
	}
	wdReset.ResetAfterResume(t0.Add(3*time.Minute + 5*time.Second))
	if _, _, tripped := wdReset.Check(t0.Add(3*time.Minute+10*time.Second), pluginsdk.VMTelemetry{ColdRebootCount: 3}, StageInstallWait, false); tripped {
		t.Fatal("ResetAfterResume must prevent immediate re-trip on stale reboot events")
	}
	wdReset.ResetRebootWindow(t0.Add(4 * time.Minute))
	if _, _, tripped := wdReset.Check(t0.Add(4*time.Minute+5*time.Second), pluginsdk.VMTelemetry{ColdRebootCount: 4}, StageSetupAssistant, false); tripped {
		t.Fatal("ResetRebootWindow must allow intentional Stage 4 restart without tripping Stage 5")
	}
}

func TestBeginSessionFailureStillEndsSession(t *testing.T) {
	dataDir := t.TempDir()
	eng, err := rules.LoadEngine(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	mh := &mockHost{
		beginErr: errors.New("authorization denied"),
	}
	cfg := RunConfig{
		VM:          "builtin.driver.reims-macos::begin-fail",
		Mode:        ModeRecoveryOnly,
		GuestLang:   "zh-Hans:0",
		SLAAccepted: true,
	}
	r, err := New(mh, &mockLocator{host: mh}, eng, dataDir, cfg, Options{DisableSleep: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r.Start(ctx)
	r.Wait()

	if st := r.Status(); st.Status != StatusFailed {
		t.Fatalf("expected StatusFailed when BeginSession fails, got %+v", st)
	}
	if !mh.sessionEnded {
		t.Fatal("expected EndSession to be called even when BeginSession fails so host restores manual guide")
	}
}

func TestPermissionDeniedInTerminalFlowFailsImmediately(t *testing.T) {
	t.Run("hotkey confirmation_denied fails immediately without menu fallback or typing", func(t *testing.T) {
		dataDir := t.TempDir()
		eng, err := rules.LoadEngine(dataDir)
		if err != nil {
			t.Fatal(err)
		}
		mh := &mockHost{
			keyPressErr: errors.New("confirmation_denied: user denied recovery permission"),
			screens: []mockScreen{
				{rois: map[string]vision.ROIScan{
					"menu_bar": scanText("实用工具", image.Rect(200, 4, 280, 28)),
					"body":     scanText("重新安装 macOS", image.Rect(400, 250, 800, 310)),
				}},
			},
		}
		cfg := RunConfig{
			VM:          "builtin.driver.reims-macos::deny-hotkey",
			Mode:        ModeRecoveryOnly,
			GuestLang:   "zh-Hans:0",
			SLAAccepted: true,
		}
		_ = saveCheckpoint(dataDir, Checkpoint{
			Version: 1,
			VM:      cfg.VM,
			Stage:   StageOfflineTerminal,
			Status:  StatusRunning,
			Config:  cfg,
		})
		r, err := New(mh, &mockLocator{host: mh}, eng, dataDir, cfg, Options{DisableSleep: true})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		r.Start(ctx)
		r.Wait()

		st := r.Status()
		if st.Status != StatusFailed || st.PauseReason != "permission_denied" {
			t.Fatalf("expected StatusFailed/permission_denied, got %+v", st)
		}
		if len(mh.clicks) != 0 || len(mh.typedTexts) != 0 {
			t.Fatalf("must not fall through to menu click or typing on permission denial: clicks=%v texts=%v", mh.clicks, mh.typedTexts)
		}
		if !mh.sessionEnded {
			t.Fatal("expected EndSession called on permission denial")
		}
	})

	t.Run("waitForTerminalReady confirmation_denied fails immediately", func(t *testing.T) {
		dataDir := t.TempDir()
		eng, err := rules.LoadEngine(dataDir)
		if err != nil {
			t.Fatal(err)
		}
		mh := &mockHost{
			screenshotErrAt: 2,
			screenshotErr:   errors.New("confirmation_denied: user denied installer permission"),
			screens: []mockScreen{
				{rois: map[string]vision.ROIScan{
					"menu_bar": scanText("实用工具", image.Rect(200, 4, 280, 28)),
					"body":     scanText("重新安装 macOS", image.Rect(400, 250, 800, 310)),
				}},
				{rois: map[string]vision.ROIScan{
					"menu_bar": scanText("终端 Shell 编辑", image.Rect(40, 4, 260, 28)),
				}},
			},
		}
		cfg := RunConfig{
			VM:          "builtin.driver.reims-macos::deny-wait-term",
			Mode:        ModeRecoveryOnly,
			GuestLang:   "zh-Hans:0",
			SLAAccepted: true,
		}
		_ = saveCheckpoint(dataDir, Checkpoint{
			Version: 1,
			VM:      cfg.VM,
			Stage:   StageOfflineTerminal,
			Status:  StatusRunning,
			Config:  cfg,
		})
		r, err := New(mh, &mockLocator{host: mh}, eng, dataDir, cfg, Options{DisableSleep: true})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		r.Start(ctx)
		r.Wait()

		st := r.Status()
		if st.Status != StatusFailed || st.PauseReason != "permission_denied" {
			t.Fatalf("expected StatusFailed/permission_denied, got %+v", st)
		}
		if len(mh.clicks) != 0 || len(mh.typedTexts) != 0 {
			t.Fatalf("must not fall through to menu click or typing on waitForTerminalReady denial: clicks=%v texts=%v", mh.clicks, mh.typedTexts)
		}
		if !mh.sessionEnded {
			t.Fatal("expected EndSession called on permission denial")
		}
	})
}

func TestStaleResumeTokenNeverBypassesSafetyPauseAndStopBeforeStartNeverDeadlocks(t *testing.T) {
	dataDir := t.TempDir()
	eng, err := rules.LoadEngine(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := RunConfig{
		VM:          "builtin.driver.reims-macos::stale-resume",
		Mode:        ModeRecoveryOnly,
		GuestLang:   "zh-Hans:0",
		SLAAccepted: true,
	}

	// 1. Stop before Start must unblock Wait immediately and prevent BeginSession.
	mhStopped := &mockHost{}
	rStopped, err := New(mhStopped, &mockLocator{host: mhStopped}, eng, dataDir, cfg, Options{DisableSleep: true})
	if err != nil {
		t.Fatal(err)
	}
	rStopped.Stop()
	rStopped.Start(context.Background())
	rStopped.Wait()
	if mhStopped.sessionBegan {
		t.Fatal("Stop() before Start() must prevent BeginSession from running")
	}

	// 2. An earlier Pause+Resume while not blocked in pauseAndWaitResume must NOT
	//    leave a stale token in resumeCh that auto-skips a later safety pause.
	mh := &mockHost{}
	r, err := New(mh, &mockLocator{host: mh}, eng, dataDir, cfg, Options{DisableSleep: true})
	if err != nil {
		t.Fatal(err)
	}
	r.PauseByUser("user_paused")
	r.Resume()

	pCtx, pCancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer pCancel()
	pauseErr := r.pauseAndWaitResume(pCtx, "high_risk_guard:erase", "Paused on erase prompt", "Erase disk")
	if !errors.Is(pauseErr, context.DeadlineExceeded) {
		t.Fatalf("stale resume token bypassed safety pause! err=%v", pauseErr)
	}
}

func TestWatchdogResumeAcknowledgesQemuErrorAndExtendsTimeout(t *testing.T) {
	t0 := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	wd := NewWatchdog(WatchdogConfig{TotalInstallTimeout: 30 * time.Minute}, t0)

	// 1. Fatal QEMU error trips once, then Resume acknowledges that exact line so
	//    it does not infinite-loop; a brand-new fatal line still trips.
	tel := pluginsdk.VMTelemetry{QemuErrors: []string{"fatal: device init failed"}}
	if reason, _, tripped := wd.Check(t0.Add(time.Minute), tel, StageInstallWait, false); !tripped || reason != "qemu_fatal_error" {
		t.Fatalf("expected qemu_fatal_error, got %q tripped=%v", reason, tripped)
	}
	wd.ResetAfterResume(t0.Add(2 * time.Minute))
	if reason, _, tripped := wd.Check(t0.Add(3*time.Minute), tel, StageInstallWait, false); tripped {
		t.Fatalf("acknowledged qemu error re-tripped after Resume: %q", reason)
	}
	// ResetRebootWindow (triggered on Stage 3/4 transitions) must preserve ackedQemuErrors.
	wd.ResetRebootWindow(t0.Add(3*time.Minute + 30*time.Second))
	if reason, _, tripped := wd.Check(t0.Add(3*time.Minute+45*time.Second), tel, StageSetupAssistant, false); tripped {
		t.Fatalf("acknowledged qemu error re-tripped after ResetRebootWindow: %q", reason)
	}
	tel2 := pluginsdk.VMTelemetry{QemuErrors: []string{"fatal: device init failed", "fatal: second crash"}}
	if reason, _, tripped := wd.Check(t0.Add(4*time.Minute), tel2, StageInstallWait, false); !tripped || reason != "qemu_fatal_error" {
		t.Fatalf("new qemu error must still trip watchdog, got %q tripped=%v", reason, tripped)
	}

	// 2. TotalInstallTimeout trips, and Resume extends the budget instead of re-tripping immediately.
	wdTO := NewWatchdog(WatchdogConfig{TotalInstallTimeout: 10 * time.Minute}, t0)
	if reason, _, tripped := wdTO.Check(t0.Add(11*time.Minute), pluginsdk.VMTelemetry{}, StageInstallWait, true); !tripped || reason != "install_timeout" {
		t.Fatalf("expected install_timeout, got %q tripped=%v", reason, tripped)
	}
	wdTO.ResetAfterResume(t0.Add(12 * time.Minute))
	if reason, _, tripped := wdTO.Check(t0.Add(13*time.Minute), pluginsdk.VMTelemetry{}, StageInstallWait, true); tripped {
		t.Fatalf("install_timeout re-tripped immediately after Resume: %q", reason)
	}
}

func TestRedactDiagnosticTextUnicodeAndUTF8Truncation(t *testing.T) {
	cfg := RunConfig{FullName: "Alice", AccountName: "alice"}
	// Turkish capital dotted I (İ -> i\u0307) changes byte length on strings.ToLower;
	// previously caused a slice bounds panic or UTF-8 corruption.
	raw := "İSTANBUL " + strings.Repeat("中文诊断信息", 300) + " ALICE"
	got := RedactDiagnosticText(raw, cfg)
	if !utf8.ValidString(got) {
		t.Fatalf("RedactDiagnosticText produced invalid UTF-8")
	}
	if strings.Contains(strings.ToLower(got), "alice") {
		t.Fatalf("expected user name to be redacted, got %q", got)
	}
}

func TestStaleAndNormalPhaseRunningCheckpointsReorientSafely(t *testing.T) {
	eng, err := rules.LoadEngine(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	// 1. Stale (>2h old) StatusRunning checkpoint falls back to StageBootRecovery.
	dataDir := t.TempDir()
	vmKey := "builtin.driver.reims-macos:stale-crash"
	cfg := RunConfig{VM: vmKey, Mode: ModeRecoveryOnly, GuestLang: "zh-Hans:0", SLAAccepted: true}
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	staleCP := Checkpoint{
		Version:   1,
		VM:        vmKey,
		Stage:     StageOfflineTerminal,
		Status:    StatusRunning,
		Config:    cfg,
		StartedAt: now.Add(-5 * time.Hour),
		UpdatedAt: now.Add(-3 * time.Hour),
	}
	raw, _ := json.Marshal(staleCP)
	if err := os.MkdirAll(filepath.Join(dataDir, "runs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(checkpointPath(dataDir, vmKey), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	mh := &mockHost{}
	r, err := New(mh, &mockLocator{host: mh}, eng, dataDir, cfg, Options{
		DisableSleep: true,
		NowFunc:      func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := r.Status().Stage; got != StageBootRecovery {
		t.Fatalf("stale StatusRunning checkpoint stage = %q, want %q", got, StageBootRecovery)
	}

	// 2. Fresh StatusRunning checkpoint at StageOfflineTerminal re-orients when
	//    telemetry reports Phase=normal + FinishInstallDone=true (never fires Recovery hotkeys).
	dataDir2 := t.TempDir()
	vmKey2 := "builtin.driver.reims-macos:normal-reorient"
	cfg2 := RunConfig{VM: vmKey2, Mode: ModeRecoveryOnly, GuestLang: "zh-Hans:0", SLAAccepted: true}
	if err := saveCheckpoint(dataDir2, Checkpoint{
		Version:           1,
		VM:                vmKey2,
		Stage:             StageOfflineTerminal,
		Status:            StatusRunning,
		FinishInstallDone: true,
		Config:            cfg2,
		StartedAt:         time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	mh2 := &mockHost{
		telemetry: pluginsdk.VMTelemetry{State: "running", Phase: "normal"},
		screens: []mockScreen{{
			rois: map[string]vision.ROIScan{
				"title_band": scanText("选择国家或地区", image.Rect(300, 120, 900, 180)),
			},
		}},
	}
	r2, err := New(mh2, &mockLocator{host: mh2}, eng, dataDir2, cfg2, Options{DisableSleep: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	r2.Start(ctx)
	r2.Wait()
	if st := r2.Status(); st.Status != StatusCompleted {
		t.Fatalf("expected normal-phase re-oriented run to complete, got %+v", st)
	}
	for _, k := range mh2.keys {
		if strings.Contains(k, "meta_l") {
			t.Fatalf("normal-phase re-oriented run must not send Recovery Terminal hotkey, saw keys=%v", mh2.keys)
		}
	}
}

func TestCheckpointPathCollisionFreeAndValidatesVMRef(t *testing.T) {
	dataDir := t.TempDir()
	// Distinct keys whose naive separator replacement would collide must get distinct paths.
	p1 := checkpointPath(dataDir, "a/b")
	p2 := checkpointPath(dataDir, "a_b")
	p3 := checkpointPath(dataDir, "VM1")
	p4 := checkpointPath(dataDir, "vm1")
	if p1 == p2 {
		t.Fatalf("a/b and a_b collided at %q", p1)
	}
	if p3 == p4 {
		t.Fatalf("VM1 and vm1 collided at %q", p3)
	}
	runsDir := filepath.Join(dataDir, "runs")
	for _, key := range []string{"..", ".", "CON", "NUL", `..\..\evil`} {
		p := checkpointPath(dataDir, key)
		if filepath.Dir(p) != runsDir {
			t.Fatalf("checkpointPath(%q) escaped runs dir: %q", key, p)
		}
		base := strings.ToUpper(filepath.Base(p))
		if base == "CON.JSON" || base == "NUL.JSON" || base == "...JSON" {
			t.Fatalf("checkpointPath(%q) produced unsafe filename %q", key, base)
		}
	}

	// ValidateConfig must reject "."/".." and control characters in VM ref.
	for _, badVM := range []string{"..", ".", "vm\x00name", "vm\nname"} {
		cfg := RunConfig{VM: badVM, Mode: ModeRecoveryOnly, GuestLang: "zh-Hans:0", SLAAccepted: true}
		if err := ValidateConfig(&cfg); err == nil {
			t.Fatalf("expected ValidateConfig to reject bad VM %q", badVM)
		}
	}
}

func TestRedactDiagnosticTextScrubsPIIAndHardwareIdentifiers(t *testing.T) {
	raw := "User Alice (alice@example.com) on 192.168.1.42 MAC aa:bb:cc:dd:ee:ff " +
		"UUID 123e4567-e89b-12d3-a456-426614174000 serial C02ABC123456 " +
		`path /Users/alice/Documents/secret C:\Users\alice\Desktop\file ` +
		"token=0123456789abcdef0123456789abcdef01234567"
	got := RedactDiagnosticText(raw, RunConfig{FullName: "Alice", AccountName: "alice"})
	for _, leak := range []string{
		"alice", "Alice", "example.com", "192.168.1.42", "aa:bb:cc:dd:ee:ff",
		"123e4567-e89b-12d3-a456-426614174000", "C02ABC123456",
		"/Users/alice", `C:\Users\alice`, "0123456789abcdef0123456789abcdef",
	} {
		if strings.Contains(got, leak) {
			t.Fatalf("RedactDiagnosticText leaked %q in %q", leak, got)
		}
	}
}

func TestWatchdogResetRebootWindowRebaselinesColdRebootCount(t *testing.T) {
	t0 := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	wd := NewWatchdog(WatchdogConfig{BootLoopThreshold: 3, BootLoopWindow: 5 * time.Minute}, t0)

	// Observe 1 cold reboot before intentional Stage 4 restart.
	wd.Check(t0.Add(20*time.Second), pluginsdk.VMTelemetry{ColdRebootCount: 1}, StageInstallWait, false)
	// Intentional Stage 4 restart happens -> ResetRebootWindow called.
	wd.ResetRebootWindow(t0.Add(40 * time.Second))
	// First post-restart Check observes ColdRebootCount=2 (the intentional restart) — must NOT count.
	if reason, _, tripped := wd.Check(t0.Add(60*time.Second), pluginsdk.VMTelemetry{ColdRebootCount: 2}, StageSetupAssistant, false); tripped {
		t.Fatalf("intentional restart tripped watchdog: %s", reason)
	}
	// Two subsequent reboots must still stay below threshold 3.
	if reason, _, tripped := wd.Check(t0.Add(80*time.Second), pluginsdk.VMTelemetry{ColdRebootCount: 3}, StageSetupAssistant, false); tripped {
		t.Fatalf("1st post-reset reboot tripped watchdog: %s", reason)
	}
	if reason, _, tripped := wd.Check(t0.Add(100*time.Second), pluginsdk.VMTelemetry{ColdRebootCount: 4}, StageSetupAssistant, false); tripped {
		t.Fatalf("2nd post-reset reboot tripped watchdog (intentional restart was wrongly counted): %s", reason)
	}
	// 3rd genuine post-reset reboot trips boot_loop_detected.
	if reason, _, tripped := wd.Check(t0.Add(120*time.Second), pluginsdk.VMTelemetry{ColdRebootCount: 5}, StageSetupAssistant, false); !tripped || reason != "boot_loop_detected" {
		t.Fatalf("expected boot_loop_detected on 3rd genuine post-reset reboot, got tripped=%v reason=%q", tripped, reason)
	}
}

func TestRedactDiagnosticTextRespectsWordBoundaryForShortNames(t *testing.T) {
	cfg := RunConfig{FullName: "Li", AccountName: "us"}
	in := "Click Login using files. Welcome Li! User: us."
	got := RedactDiagnosticText(in, cfg)
	if !strings.Contains(got, "Click Login using files.") {
		t.Fatalf("short names mangled common diagnostic words: %q", got)
	}
	if strings.Contains(got, "Welcome Li") || strings.Contains(got, "User: us") {
		t.Fatalf("standalone short names were not redacted: %q", got)
	}
	if !strings.Contains(got, "Welcome <user>!") || !strings.Contains(got, "User: <user>.") {
		t.Fatalf("expected standalone short names replaced with <user>, got %q", got)
	}

	// Short CJK names (no spaces between characters) must still be redacted inside adjacent CJK text.
	cjkGot := RedactDiagnosticText("欢迎李明使用李明的Mac", RunConfig{FullName: "李明"})
	if strings.Contains(cjkGot, "李明") {
		t.Fatalf("short CJK name leaked inside adjacent CJK text: %q", cjkGot)
	}
	if cjkGot != "欢迎<user>使用<user>的Mac" {
		t.Fatalf("unexpected CJK redaction result: %q", cjkGot)
	}
}
