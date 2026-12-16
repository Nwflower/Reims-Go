package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
)

func TestMultiKindStateDowngradeRoundTrip(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{DataRoot: dir, ActiveRuntime: "intel-a"}
	writeFakeRuntime(t, filepath.Join(cfg.RuntimesDir(), "intel-a"), Manifest{Commit: "intel-a", BuiltAt: "2026-01-01T00:00:00Z"})
	writeFakeRuntime(t, filepath.Join(cfg.RuntimesDir(), "intel-b"), Manifest{Commit: "intel-b", BuiltAt: "2026-01-02T00:00:00Z"})
	writeFakeRuntime(t, filepath.Join(cfg.RuntimesDir(), StambhaKind, "arm-1"), Manifest{Commit: "arm-1", Kind: StambhaKind, BuiltAt: "2026-01-01T00:00:00Z"})
	writeFakeRuntime(t, filepath.Join(cfg.RuntimesDir(), StambhaKind, "arm-2"), Manifest{Commit: "arm-2", Kind: StambhaKind, BuiltAt: "2026-01-02T00:00:00Z"})
	if err := config.Save("", cfg); err != nil {
		t.Fatal(err)
	}

	// Select non-default kind arm-1; legacy ActiveRuntime must remain intel-a.
	if err := ActivateForKind(context.Background(), cfg, StambhaKind, "arm-1", nil); err != nil {
		t.Fatalf("ActivateForKind(stambha) failed: %v", err)
	}
	if cfg.ActiveRuntime != "intel-a" {
		t.Fatalf("legacy ActiveRuntime polluted: got %q, want intel-a", cfg.ActiveRuntime)
	}
	gotArm, err := ResolveForKind(cfg, StambhaKind)
	if err != nil || gotArm.Commit != "arm-1" {
		t.Fatalf("ResolveForKind(stambha) = (%+v, %v), want arm-1", gotArm, err)
	}

	// Active non-default runtime must be protected from Remove.
	if _, err := Remove(cfg, StambhaKind+"/arm-1"); !errors.Is(err, ErrRemoveActive) {
		t.Fatalf("Remove active non-default runtime = %v, want ErrRemoveActive", err)
	}

	// Case 1: Older client writes unrelated setting into reims-go.json without
	// changing active_runtime -> multi-kind selection must survive.
	oldCfg := *cfg
	oldCfg.RuntimeChannel = ChannelAlpha
	if err := config.Save("", &oldCfg); err != nil {
		t.Fatal(err)
	}
	state, err := LoadMultiKindState(&oldCfg)
	if err != nil {
		t.Fatal(err)
	}
	if state.ActiveForKind(DefaultKind) != "intel-a" || state.ActiveForKind(StambhaKind) != "arm-1" {
		t.Fatalf("unrelated old-client save lost multi-kind state: %+v", state)
	}

	// Case 2: Older client switches default runtime in reims-go.json to intel-b ->
	// DefaultKind must follow intel-b while StambhaKind keeps arm-1.
	oldCfg.ActiveRuntime = "intel-b"
	if err := config.Save("", &oldCfg); err != nil {
		t.Fatal(err)
	}
	state, err = LoadMultiKindState(&oldCfg)
	if err != nil {
		t.Fatal(err)
	}
	if state.ActiveForKind(DefaultKind) != "intel-b" || state.ActiveForKind(StambhaKind) != "arm-1" {
		t.Fatalf("legacy default switch arbitration failed: %+v", state)
	}

	// Case 3: A process holding a stale cfg.ActiveRuntime ("intel-a") activating
	// a non-default kind must refresh from disk first so it never overwrites
	// DefaultKind ("intel-b") or LastLegacyActive in runtimes-state.json.
	if err := ActivateForKind(context.Background(), cfg, StambhaKind, "arm-2", nil); err != nil {
		t.Fatalf("ActivateForKind with stale cfg failed: %v", err)
	}
	state, err = LoadMultiKindState(&oldCfg)
	if err != nil {
		t.Fatal(err)
	}
	if state.ActiveForKind(DefaultKind) != "intel-b" || state.LastLegacyActive != "intel-b" || state.ActiveForKind(StambhaKind) != "arm-2" {
		t.Fatalf("stale cfg clobbered default selection: %+v", state)
	}

	// Case 4: Explicitly clearing DefaultKind must not resurrect stale cfg.ActiveRuntime.
	state.SetActiveForKind(DefaultKind, "")
	if err := SaveMultiKindState(&oldCfg, state); err != nil {
		t.Fatal(err)
	}
	clearedCfg := oldCfg
	clearedCfg.ActiveRuntime = ""
	reloaded, err := LoadMultiKindState(&clearedCfg)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.ActiveForKind(DefaultKind) != "" || reloaded.LastLegacyActive != "" || reloaded.ActiveForKind(StambhaKind) != "arm-2" {
		t.Fatalf("cleared DefaultKind resurrected stale ActiveRuntime: %+v", reloaded)
	}

	// Case 5: Corrupted runtimes-state.json must make Remove fail closed instead
	// of allowing deletion of an active non-default runtime.
	if err := os.WriteFile(filepath.Join(dir, MultiKindStateFile), []byte("{corrupt"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Remove(&oldCfg, StambhaKind+"/arm-2"); err == nil {
		t.Fatal("Remove succeeded despite corrupt runtimes-state.json")
	}
}

func TestKindRegistryEndToEndWithListAndControlPath(t *testing.T) {
	kr := NewKindRegistry()
	if err := kr.Register(KindSpec{
		Kind:              "qemu-ovmf",
		NameEn:            "QEMU OVMF",
		ControlExecutable: "ovmf-ctl",
		UtilityExecutable: "ovmf-util",
		RequiredFiles:     []string{"bin/ovmf-ctl.exe"},
		PluginID:          "plugin.linux",
	}); err != nil {
		t.Fatalf("Register custom kind failed: %v", err)
	}

	dir := t.TempDir()
	cfg := &config.Config{DataRoot: dir}
	writeFakeRuntime(t, filepath.Join(cfg.RuntimesDir(), "qemu-ovmf", "v1"), Manifest{
		Commit:     "v1",
		Kind:       "qemu-ovmf",
		RuntimeAPI: "1.2.0",
		BuiltAt:    "2026-02-01T00:00:00Z",
	})

	list, err := ListWithRegistry(cfg, kr)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListWithRegistry = (%+v, %v)", list, err)
	}
	if list[0].Spec.ControlExecutable != "ovmf-ctl" {
		t.Fatalf("expected custom ControlExecutable from KindRegistry, got %+v", list[0].Spec)
	}
	if list[0].ControlPath() == "" {
		t.Fatal("expected non-empty ControlPath for registered custom kind")
	}

	resolved, err := ResolveForKindWithRegistry(cfg, "qemu-ovmf", kr)
	if err != nil || resolved.Spec.UtilityExecutable != "ovmf-util" {
		t.Fatalf("ResolveForKindWithRegistry = (%+v, %v)", resolved, err)
	}
}

func TestActivateQuarantinesCorruptMultiKindStateAndSelfHeals(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{DataRoot: dir, ActiveRuntime: "intel-a"}
	writeFakeRuntime(t, filepath.Join(cfg.RuntimesDir(), "intel-a"), Manifest{Commit: "intel-a", BuiltAt: "2026-01-01T00:00:00Z"})
	writeFakeRuntime(t, filepath.Join(cfg.RuntimesDir(), "intel-b"), Manifest{Commit: "intel-b", BuiltAt: "2026-01-02T00:00:00Z"})
	writeFakeRuntime(t, filepath.Join(cfg.RuntimesDir(), StambhaKind, "arm-1"), Manifest{Commit: "arm-1", Kind: StambhaKind, BuiltAt: "2026-01-02T00:00:00Z"})
	if err := config.Save("", cfg); err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(dir, MultiKindStateFile)
	corruptPayload := []byte("{corrupt-user-state")
	if err := os.WriteFile(statePath, corruptPayload, 0o644); err != nil {
		t.Fatal(err)
	}

	var warnings []error
	if err := Activate(context.Background(), cfg, "intel-b", func(err error) {
		warnings = append(warnings, err)
	}); err != nil {
		t.Fatalf("Activate default runtime with corrupt %s failed: %v", MultiKindStateFile, err)
	}
	if cfg.ActiveRuntime != "intel-b" {
		t.Fatalf("ActiveRuntime = %q, want intel-b", cfg.ActiveRuntime)
	}
	if len(warnings) == 0 {
		t.Fatalf("expected warning callback when backing up corrupt %s", MultiKindStateFile)
	}

	// Original corrupt bytes must be preserved in a .corrupt-* backup file.
	backups, err := filepath.Glob(filepath.Join(dir, MultiKindStateFile+".corrupt-*"))
	if err != nil || len(backups) != 1 {
		t.Fatalf("expected 1 corrupt backup file, got %v (err=%v)", backups, err)
	}
	backupRaw, err := os.ReadFile(backups[0])
	if err != nil {
		t.Fatal(err)
	}
	if string(backupRaw) != string(corruptPayload) {
		t.Fatalf("corrupt backup mismatch: got %q, want %q", string(backupRaw), string(corruptPayload))
	}

	// Rebuilt live runtimes-state.json must be healthy so non-default ActivateForKind works again.
	if err := ActivateForKind(context.Background(), cfg, StambhaKind, "arm-1", nil); err != nil {
		t.Fatalf("ActivateForKind after self-heal failed: %v", err)
	}
	state, err := LoadMultiKindState(cfg)
	if err != nil {
		t.Fatalf("LoadMultiKindState after self-heal failed: %v", err)
	}
	if state.ActiveForKind(DefaultKind) != "intel-b" || state.ActiveForKind(StambhaKind) != "arm-1" {
		t.Fatalf("unexpected healed state: %+v", state)
	}
}
