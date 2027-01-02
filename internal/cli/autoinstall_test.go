package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/control"
	"github.com/Nwflower/reims-go/internal/coreipc"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
)

func captureStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	orig := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	runErr := fn()
	_ = w.Close()
	os.Stdout = orig
	raw, _ := io.ReadAll(r)
	_ = r.Close()
	return string(raw), runErr
}

func TestVMAutoInstallForwardsStatefulCommandsToDesktopControl(t *testing.T) {
	origCall := callDesktopAutoInstall
	origPID := desktopPIDForAutoInstall
	t.Cleanup(func() {
		callDesktopAutoInstall = origCall
		desktopPIDForAutoInstall = origPID
	})

	var calls []control.AutoInstallRequest
	callDesktopAutoInstall = func(_ context.Context, req control.AutoInstallRequest, out any) error {
		calls = append(calls, req)
		payload, _ := json.Marshal(map[string]any{"forwarded": req.Action, "vm": req.VMName})
		return json.Unmarshal(payload, out)
	}

	cfg := config.Default()
	cfg.DataRoot = t.TempDir()

	for _, tc := range []struct {
		args       []string
		wantAction string
		wantVM     string
	}{
		{[]string{"status"}, "status", ""},
		{[]string{"status", "tahoe"}, "status", "tahoe"},
		{[]string{"resume", "tahoe"}, "resume", "tahoe"},
		{[]string{"stop", "tahoe"}, "stop", "tahoe"},
		{[]string{"diagnostic", "tahoe"}, "diagnostic", "tahoe"},
	} {
		out, err := captureStdout(t, func() error {
			return cmdVMAutoInstall(cfg, i18n.EnUS, tc.args)
		})
		if err != nil {
			t.Fatalf("cmdVMAutoInstall(%v) failed: %v", tc.args, err)
		}
		if !strings.Contains(out, `"forwarded": "`+tc.wantAction+`"`) {
			t.Fatalf("cmdVMAutoInstall(%v) output = %s, want forwarded=%s", tc.args, out, tc.wantAction)
		}
	}
	if len(calls) != 5 {
		t.Fatalf("expected 5 forwarded control calls, got %d", len(calls))
	}
	if calls[0].DataRoot != cfg.DataRoot || calls[2].VMName != "tahoe" {
		t.Fatalf("unexpected forwarded calls: %+v", calls)
	}
}

func TestVMAutoInstallResumeAndStopOfflineSafety(t *testing.T) {
	origCall := callDesktopAutoInstall
	origPID := desktopPIDForAutoInstall
	t.Cleanup(func() {
		callDesktopAutoInstall = origCall
		desktopPIDForAutoInstall = origPID
	})

	cfg := config.Default()
	cfg.DataRoot = t.TempDir()

	// 1. resume without running desktop must refuse instead of spawning a short-lived CLI runner.
	callDesktopAutoInstall = func(_ context.Context, _ control.AutoInstallRequest, _ any) error {
		return os.ErrNotExist
	}
	desktopPIDForAutoInstall = func(context.Context) (uint32, error) { return 0, nil }
	if err := cmdVMAutoInstall(cfg, i18n.EnUS, []string{"resume", "tahoe"}); err == nil || !strings.Contains(err.Error(), "desktop app") {
		t.Fatalf("expected resume refusal when desktop is not running, got %v", err)
	}

	// 2. resume when desktop uses a different data root must also refuse clearly.
	callDesktopAutoInstall = func(_ context.Context, _ control.AutoInstallRequest, _ any) error {
		return errors.New("data_root_mismatch: running desktop app uses a different data directory")
	}
	if err := cmdVMAutoInstall(cfg, i18n.EnUS, []string{"resume", "tahoe"}); err == nil || !strings.Contains(err.Error(), "same data directory") {
		t.Fatalf("expected data_root_mismatch refusal on resume, got %v", err)
	}

	// 3. stop when desktop window IS running but control pipe failed must refuse to avoid split-brain.
	callDesktopAutoInstall = func(_ context.Context, _ control.AutoInstallRequest, _ any) error {
		return os.ErrNotExist
	}
	desktopPIDForAutoInstall = func(context.Context) (uint32, error) { return 9999, nil }
	if err := cmdVMAutoInstall(cfg, i18n.EnUS, []string{"stop", "tahoe"}); err == nil || !strings.Contains(err.Error(), "desktop app is running") {
		t.Fatalf("expected stop split-brain refusal when desktop PID active, got %v", err)
	}
}

func TestVMAutoInstallStatusOfflineReadsPersistedCheckpoints(t *testing.T) {
	useVGPUInstaller(t)
	origCall := callDesktopAutoInstall
	origPID := desktopPIDForAutoInstall
	t.Cleanup(func() {
		callDesktopAutoInstall = origCall
		desktopPIDForAutoInstall = origPID
	})
	callDesktopAutoInstall = func(_ context.Context, _ control.AutoInstallRequest, _ any) error {
		return os.ErrNotExist
	}
	desktopPIDForAutoInstall = func(context.Context) (uint32, error) { return 0, nil }

	cfg := config.Default()
	cfg.DataRoot = t.TempDir()
	pluginDataDir := filepath.Join(cfg.DataRoot, "plugins", "data", "builtin.macos.autoinstall")
	vmKey := driver.NewVMRef(driver.BuiltinReimsMacOSDriverID, "offline-cp").Key()

	// Seed a paused checkpoint directly on disk under runs/.
	if err := os.MkdirAll(filepath.Join(pluginDataDir, "runs"), 0o755); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{
		"version":    1,
		"vm":         vmKey,
		"stage":      "stage3_install_wait",
		"status":     "paused_for_user",
		"message":    "Waiting for user",
		"started_at": time.Now().UTC().Format(time.RFC3339),
		"updated_at": time.Now().UTC().Format(time.RFC3339),
	})
	if err := os.WriteFile(filepath.Join(pluginDataDir, "runs", "seed.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	out, err := captureStdout(t, func() error {
		return cmdVMAutoInstall(cfg, i18n.EnUS, []string{"status"})
	})
	if err != nil {
		t.Fatalf("offline status without vm failed: %v", err)
	}
	if !strings.Contains(out, vmKey) || !strings.Contains(out, "paused_for_user") {
		t.Fatalf("offline status must report persisted checkpoint instead of empty runs, got:\n%s", out)
	}
}

func TestOfflineStopRequiresConfirmedAbsence(t *testing.T) {
	oldCall, oldOwner := callDesktopAutoInstall, desktopPIDForAutoInstall
	defer func() { callDesktopAutoInstall = oldCall; desktopPIDForAutoInstall = oldOwner }()
	callDesktopAutoInstall = func(context.Context, control.AutoInstallRequest, any) error { return os.ErrNotExist }
	cfg := &config.Config{DataRoot: t.TempDir()}
	for _, cause := range []error{coreipc.ErrAuth, context.DeadlineExceeded, os.ErrPermission} {
		desktopPIDForAutoInstall = func(context.Context) (uint32, error) { return 0, cause }
		if err := cmdVMAutoInstall(cfg, i18n.EnUS, []string{"stop", "guest"}); !errors.Is(err, cause) {
			t.Fatalf("discovery %v: %v", cause, err)
		}
	}
	if entries, err := os.ReadDir(cfg.DataRoot); err != nil || len(entries) != 0 {
		t.Fatalf("local fallback: %v %v", entries, err)
	}
}
