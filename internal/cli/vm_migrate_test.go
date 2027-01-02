package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
	"github.com/Nwflower/reims-go/internal/macos/macosdriver"
	"github.com/Nwflower/reims-go/internal/macos/opencore"
	"github.com/Nwflower/reims-go/internal/macos/registry"
)

func TestParseVMMigrateArgsAndQuery(t *testing.T) {
	t.Run("name before flags", func(t *testing.T) {
		got, err := parseVMMigrateArgs([]string{"tahoe", "--check", "--json"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.Name != "tahoe" || !got.Check || !got.JSON || got.Rollback {
			t.Fatalf("unexpected parsed flags: %+v", got)
		}
		if !vmMigrateQuery([]string{"tahoe", "--check", "--json"}) {
			t.Fatal("vmMigrateQuery should return true for --check")
		}
	})

	t.Run("flags before name", func(t *testing.T) {
		got, err := parseVMMigrateArgs([]string{"--discard-legacy-suspend", "--upgrade-nvme", "--json", "sonoma"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.Name != "sonoma" || !got.DiscardLegacySuspend || !got.UpgradeNVMe || !got.JSON || got.Check {
			t.Fatalf("unexpected parsed flags: %+v", got)
		}
		if vmMigrateQuery([]string{"--discard-legacy-suspend", "sonoma"}) {
			t.Fatal("vmMigrateQuery must return false for mutating migrate")
		}
	})

	t.Run("rollback flag", func(t *testing.T) {
		got, err := parseVMMigrateArgs([]string{"--rollback", "tahoe"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.Name != "tahoe" || !got.Rollback || got.Check {
			t.Fatalf("unexpected parsed flags: %+v", got)
		}
		if vmMigrateQuery([]string{"--rollback", "tahoe"}) {
			t.Fatal("vmMigrateQuery must return false for --rollback")
		}
	})

	t.Run("invalid combinations", func(t *testing.T) {
		cases := [][]string{
			{},
			{"--check"},
			{"a", "b"},
			{"--check", "--rollback", "tahoe"},
			{"--check", "--discard-legacy-suspend", "tahoe"},
			{"--check", "--upgrade-nvme", "tahoe"},
			{"--rollback", "--discard-legacy-suspend", "tahoe"},
			{"--rollback", "--upgrade-nvme", "tahoe"},
		}
		for _, args := range cases {
			if _, err := parseVMMigrateArgs(args); err == nil {
				t.Errorf("parseVMMigrateArgs(%v) succeeded, want error", args)
			}
		}
	})
}

type fakeVMMigrateBackend struct {
	vmDir      string
	report     vmMigrateReport
	migrateErr error
	rollErr    error

	gotDiscard bool
	gotNVMe    bool
	migrated   bool
	rolledBack bool
}

func (f *fakeVMMigrateBackend) ResolveVMDir(string) (string, error) { return f.vmDir, nil }
func (f *fakeVMMigrateBackend) Preflight(context.Context, string) (vmMigrateReport, error) {
	return f.report, nil
}
func (f *fakeVMMigrateBackend) Migrate(_ context.Context, _ string, discard, nvme bool) error {
	f.gotDiscard, f.gotNVMe, f.migrated = discard, nvme, true
	return f.migrateErr
}
func (f *fakeVMMigrateBackend) Rollback(context.Context, string) error {
	f.rolledBack = true
	return f.rollErr
}

func TestRunVMMigratePreflightOutputAndJSON(t *testing.T) {
	backend := &fakeVMMigrateBackend{
		vmDir: `D:\VMs\tahoe`,
		report: vmMigrateReport{
			VMDir:                `D:\VMs\tahoe`,
			Ready:                false,
			CanMigrate:           false,
			ActiveQEMUPID:        4242,
			LegacySuspend:        true,
			LegacySuspendFormats: []string{"go", "ctl"},
			MidInstallSATA:       true,
			StorageBus:           "ahci",
			Disk: vmMigrateDisk{
				Path:             `D:\VMs\tahoe\disk.qcow2`,
				Format:           "qcow2",
				Compatible:       false,
				Valid:            false,
				IncompatibleZstd: true,
				Errors:           []string{"zstd compression not supported"},
			},
			OpenCore: vmMigrateOpenCore{
				Path:           `D:\VMs\tahoe\opencore.qcow2`,
				BackupPath:     `D:\VMs\tahoe\opencore.pre-fyrun.qcow2`,
				State:          string(macosdriver.OpenCoreStateCustomEFI),
				Classification: string(opencore.EFIClassCustom),
				CustomReasons:  []string{"unknown kext WhateverGreen.kext"},
			},
			Blockers: []vmMigrateBlocker{
				{Code: string(macosdriver.BlockerActiveQEMU), Message: "active qemu.pid (PID 4242) detected"},
				{Code: string(macosdriver.BlockerLegacySuspend), Message: "legacy QEMU suspend state found", Acknowledgeable: true, Choices: []string{"Revert or discard"}},
				{Code: string(macosdriver.BlockerMidInstallSATA), Message: "mid-install SATA VM has an installer attached"},
				{Code: string(macosdriver.BlockerDiskIncompatible), Message: "disk uses zstd QCOW2 compression"},
				{Code: string(macosdriver.BlockerCustomOpenCore), Message: "custom OpenCore EFI detected"},
			},
		},
	}

	var textBuf bytes.Buffer
	if err := runVMMigrate(t.Context(), i18n.EnUS, vmMigrateFlags{Name: "tahoe", Check: true}, backend, &textBuf); err != nil {
		t.Fatalf("runVMMigrate --check failed: %v", err)
	}
	textOut := textBuf.String()
	for _, want := range []string{
		"FyRun Migration Report: tahoe",
		"PID 4242",
		"--discard-legacy-suspend",
		"mid-install SATA",
		"incompatible (zstd QCOW2)",
		"custom_efi (custom)",
		"[active_qemu_pid]",
		"[legacy_suspend]",
		"[mid_install_sata]",
		"[disk_incompatible]",
		"[custom_efi]",
	} {
		if !strings.Contains(textOut, want) {
			t.Errorf("preflight text output missing %q:\n%s", want, textOut)
		}
	}

	var jsonBuf bytes.Buffer
	if err := runVMMigrate(t.Context(), i18n.EnUS, vmMigrateFlags{Name: "tahoe", Check: true, JSON: true}, backend, &jsonBuf); err != nil {
		t.Fatalf("runVMMigrate --check --json failed: %v", err)
	}
	var decoded vmMigrateReport
	if err := json.Unmarshal(jsonBuf.Bytes(), &decoded); err != nil {
		t.Fatalf("invalid JSON output: %v\n%s", err, jsonBuf.String())
	}
	if decoded.VMName != "tahoe" || decoded.Mode != "check" || decoded.ActiveQEMUPID != 4242 ||
		!decoded.LegacySuspend || !decoded.MidInstallSATA || !decoded.Disk.IncompatibleZstd ||
		decoded.OpenCore.State != "custom_efi" || len(decoded.Blockers) != 5 {
		t.Fatalf("unexpected decoded JSON report: %+v", decoded)
	}
}

type fakeCLIMigratorImg struct {
	zstd bool
}

func (f *fakeCLIMigratorImg) Info(_ context.Context, _ string) (fyrun.ImageInfo, error) {
	return fyrun.ImageInfo{Format: "qcow2", VirtualSize: 64 << 30}, nil
}

func (f *fakeCLIMigratorImg) Check(_ context.Context, _ string) (fyrun.ImageCheckResult, error) {
	if f.zstd {
		return fyrun.ImageCheckResult{Valid: false, Errors: []string{"zstd compression type unsupported"}}, nil
	}
	return fyrun.ImageCheckResult{Valid: true}, nil
}

func (f *fakeCLIMigratorImg) Convert(_ context.Context, opts fyrun.ImgConvertOptions) error {
	raw, err := os.ReadFile(opts.Src)
	if err != nil {
		return err
	}
	return os.WriteFile(opts.Dst, raw, 0o600)
}

type fakeCLIOpenCoreTool struct{}

func (fakeCLIOpenCoreTool) Inspect(imagePath string) (opencore.VirtualSMCStatus, error) {
	raw, err := os.ReadFile(imagePath)
	if err != nil {
		return opencore.VirtualSMCStatus{Classification: opencore.EFIClassInvalid}, err
	}
	if strings.Contains(string(raw), "UPGRADED_VSMC") {
		return opencore.VirtualSMCStatus{
			Classification:        opencore.EFIClassStandard,
			Ready:                 true,
			LiluFilePresent:       true,
			VirtualSMCFilePresent: true,
			LiluConfigured:        true,
			LiluEnabled:           true,
			VirtualSMCConfigured:  true,
			VirtualSMCEnabled:     true,
			OrderValid:            true,
		}, nil
	}
	return opencore.VirtualSMCStatus{
		Classification: opencore.EFIClassStandard,
		Ready:          false,
		CanAutoUpgrade: true,
		Issues:         []string{"VirtualSMC.kext missing"},
	}, nil
}

func (fakeCLIOpenCoreTool) Upgrade(_ string, _ opencore.UpgradeOptions, dstRawPath string) error {
	return os.WriteFile(dstRawPath, []byte("UPGRADED_VSMC_IMAGE"), 0o600)
}

func TestRunVMMigrateEndToEndWithFyRunMigrator(t *testing.T) {
	dataRoot := t.TempDir()
	vmDir := filepath.Join(t.TempDir(), "tahoe")
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REIMS_CTL_CONFIG_DIR", "")
	store := registry.Store{Dir: registry.Dir(dataRoot)}
	if err := store.RegisterVM(t.Context(), "tahoe", vmDir); err != nil {
		t.Fatal(err)
	}

	vmToml := "name = \"tahoe\"\nprofile = \"q35-x86_64\"\ncpus = 4\nmemory_mib = 8192\ndisk = \"disk.qcow2\"\n\n[q35]\nopencore = \"opencore.qcow2\"\nfirmware_code = \"OVMF_CODE.fd\"\nfirmware_vars = \"OVMF_VARS.fd\"\ndisk_controller = \"ahci\"\n"
	if err := os.WriteFile(filepath.Join(vmDir, "vm.toml"), []byte(vmToml), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vmDir, "disk.qcow2"), []byte("FAKE_QCOW2"), 0o600); err != nil {
		t.Fatal(err)
	}
	origOC := []byte("ORIGINAL_OPENCORE_IMAGE")
	ocPath := filepath.Join(vmDir, "opencore.qcow2")
	if err := os.WriteFile(ocPath, origOC, 0o600); err != nil {
		t.Fatal(err)
	}
	// Stage a legacy ctl suspend marker to verify explicit --discard-legacy-suspend opt-in.
	suspendDir := filepath.Join(vmDir, "suspended")
	if err := os.MkdirAll(suspendDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(suspendDir, "state"), []byte("saved"), 0o600); err != nil {
		t.Fatal(err)
	}

	backend := &macOSFyRunMigrateBackend{
		dataRoot: dataRoot,
		migrator: macosdriver.FyRunMigrator{
			Store:    store,
			Img:      &fakeCLIMigratorImg{},
			OpenCore: fakeCLIOpenCoreTool{},
		},
	}

	// 1. --check must be read-only and report legacy_suspend + actions.
	var checkOut bytes.Buffer
	if err := runVMMigrate(t.Context(), i18n.EnUS, vmMigrateFlags{Name: "tahoe", Check: true, JSON: true}, backend, &checkOut); err != nil {
		t.Fatalf("--check failed: %v", err)
	}
	var checkRep vmMigrateReport
	if err := json.Unmarshal(checkOut.Bytes(), &checkRep); err != nil {
		t.Fatalf("decode --check JSON: %v", err)
	}
	if !checkRep.LegacySuspend || !checkRep.NeedsStorageBusNVMe || !checkRep.CanMigrate || checkRep.Ready {
		t.Fatalf("unexpected preflight report: %+v", checkRep)
	}
	if _, err := os.Stat(suspendDir); err != nil {
		t.Fatalf("--check must not remove legacy suspend directory: %v", err)
	}

	// 2. Migrate without --discard-legacy-suspend must fail closed.
	var blockedOut bytes.Buffer
	err := runVMMigrate(t.Context(), i18n.EnUS, vmMigrateFlags{Name: "tahoe"}, backend, &blockedOut)
	if !errors.Is(err, macosdriver.ErrLegacySuspendNotConfirmed) {
		t.Fatalf("migrate without --discard-legacy-suspend = %v, want ErrLegacySuspendNotConfirmed", err)
	}

	// 3. Migrate with --discard-legacy-suspend (without --upgrade-nvme) upgrades OpenCore,
	// preserves backup, clears suspend, and leaves ahci untouched.
	var migOut bytes.Buffer
	if err := runVMMigrate(t.Context(), i18n.EnUS, vmMigrateFlags{
		Name:                 "tahoe",
		DiscardLegacySuspend: true,
		JSON:                 true,
	}, backend, &migOut); err != nil {
		t.Fatalf("migrate --discard-legacy-suspend failed: %v", err)
	}
	var migRep vmMigrateReport
	if err := json.Unmarshal(migOut.Bytes(), &migRep); err != nil {
		t.Fatalf("decode migrate JSON: %v", err)
	}
	if !migRep.Migrated || migRep.LegacySuspend || migRep.OpenCore.State != "ready" || !migRep.OpenCore.BackupExists || migRep.StorageBus != "ahci" {
		t.Fatalf("unexpected migrate report: %+v", migRep)
	}
	if _, err := os.Stat(suspendDir); !os.IsNotExist(err) {
		t.Fatalf("expected legacy suspend directory to be removed, stat err = %v", err)
	}

	// 4. Explicit --upgrade-nvme switches safe non-installing ahci config to nvme.
	var nvmeOut bytes.Buffer
	if err := runVMMigrate(t.Context(), i18n.EnUS, vmMigrateFlags{
		Name:        "tahoe",
		UpgradeNVMe: true,
		JSON:        true,
	}, backend, &nvmeOut); err != nil {
		t.Fatalf("migrate --upgrade-nvme failed: %v", err)
	}
	var nvmeRep vmMigrateReport
	if err := json.Unmarshal(nvmeOut.Bytes(), &nvmeRep); err != nil {
		t.Fatalf("decode nvme migrate JSON: %v", err)
	}
	if nvmeRep.StorageBus != "nvme" || nvmeRep.NeedsStorageBusNVMe || !nvmeRep.Ready {
		t.Fatalf("expected storage_bus=nvme and ready=true, got %+v", nvmeRep)
	}

	// 5. --rollback restores opencore.pre-fyrun.qcow2 to opencore.qcow2 and preserves backup.
	var rbOut bytes.Buffer
	if err := runVMMigrate(t.Context(), i18n.EnUS, vmMigrateFlags{
		Name:     "tahoe",
		Rollback: true,
		JSON:     true,
	}, backend, &rbOut); err != nil {
		t.Fatalf("migrate --rollback failed: %v", err)
	}
	var rbRep vmMigrateReport
	if err := json.Unmarshal(rbOut.Bytes(), &rbRep); err != nil {
		t.Fatalf("decode rollback JSON: %v", err)
	}
	if !rbRep.RolledBack || rbRep.Mode != "rollback" {
		t.Fatalf("unexpected rollback report: %+v", rbRep)
	}
	restored, err := os.ReadFile(ocPath)
	if err != nil || string(restored) != string(origOC) {
		t.Fatalf("opencore.qcow2 after rollback = (%q, %v), want %q", string(restored), err, string(origOC))
	}
	backup, err := os.ReadFile(filepath.Join(vmDir, macosdriver.OpenCorePreFyRunBackupName))
	if err != nil || string(backup) != string(origOC) {
		t.Fatalf("backup after rollback = (%q, %v), want preserved %q", string(backup), err, string(origOC))
	}
}

type stubMigrateBackend struct {
	vmDir        string
	preflightErr error
	preflightRep vmMigrateReport
}

func (s *stubMigrateBackend) ResolveVMDir(string) (string, error) { return s.vmDir, nil }
func (s *stubMigrateBackend) Preflight(context.Context, string) (vmMigrateReport, error) {
	return s.preflightRep, s.preflightErr
}
func (s *stubMigrateBackend) Migrate(context.Context, string, bool, bool) error { return nil }
func (s *stubMigrateBackend) Rollback(context.Context, string) error            { return nil }

func TestVMMigrateRollbackChecksActualBackupAndMigrateSurfacesPostCheckError(t *testing.T) {
	vmDir := t.TempDir()
	backend := &stubMigrateBackend{vmDir: vmDir}

	// 1. Rollback without backup file on disk must report backup_exists=false
	// and omit the "backup preserved" text.
	var rbJSON bytes.Buffer
	if err := runVMMigrate(t.Context(), i18n.EnUS, vmMigrateFlags{Name: "mac", Rollback: true, JSON: true}, backend, &rbJSON); err != nil {
		t.Fatalf("rollback JSON: %v", err)
	}
	var rbRep vmMigrateReport
	if err := json.Unmarshal(rbJSON.Bytes(), &rbRep); err != nil {
		t.Fatal(err)
	}
	if rbRep.OpenCore.BackupExists {
		t.Fatalf("expected backup_exists=false when backup file is absent: %+v", rbRep)
	}
	var rbText bytes.Buffer
	if err := runVMMigrate(t.Context(), i18n.EnUS, vmMigrateFlags{Name: "mac", Rollback: true}, backend, &rbText); err != nil {
		t.Fatalf("rollback text: %v", err)
	}
	if strings.Contains(rbText.String(), "backup preserved") {
		t.Fatalf("rollback text falsely claimed backup preserved: %q", rbText.String())
	}

	// 2. Post-migrate Preflight error must be surfaced in both JSON and text output.
	backend.preflightErr = errors.New("registry read failed")
	var migJSON bytes.Buffer
	if err := runVMMigrate(t.Context(), i18n.EnUS, vmMigrateFlags{Name: "mac", JSON: true}, backend, &migJSON); err != nil {
		t.Fatalf("migrate JSON: %v", err)
	}
	var migRep vmMigrateReport
	if err := json.Unmarshal(migJSON.Bytes(), &migRep); err != nil {
		t.Fatal(err)
	}
	if !migRep.Migrated || !strings.Contains(migRep.PostCheckError, "registry read failed") {
		t.Fatalf("expected post_check_error in JSON report, got %+v", migRep)
	}
	var migText bytes.Buffer
	if err := runVMMigrate(t.Context(), i18n.EnUS, vmMigrateFlags{Name: "mac"}, backend, &migText); err != nil {
		t.Fatalf("migrate text: %v", err)
	}
	if !strings.Contains(migText.String(), "registry read failed") {
		t.Fatalf("expected post-migrate check warning in text output, got %q", migText.String())
	}
}
