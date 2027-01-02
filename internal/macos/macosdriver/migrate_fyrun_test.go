package macosdriver

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
	"github.com/Nwflower/reims-go/internal/macos/opencore"
	"github.com/Nwflower/reims-go/internal/macos/registry"
	"github.com/Nwflower/reims-go/internal/macos/startprep"
)

func TestMigrationDiskFailureReasons(t *testing.T) {
	for _, tc := range []struct {
		message, want string
		zstd          bool
	}{
		{"QCOW2: invalid snapshot text", "snapshot_text", false},
		{"unsupported compression type", "inspect", false},
		{"zstd-compressed QCOW2 unsupported", "inspect", true},
		{"file is locked", "inspect", false},
	} {
		m := FyRunMigrator{Img: &fakeMigratorImgTool{infoErr: errors.New(tc.message)}}
		var report MigrationReport
		m.inspectDisk(t.Context(), &report, t.TempDir(), registry.VMConfig{"disk": "disk.qcow2"})
		if report.Disk.Failure != tc.want || report.Disk.IncompatibleZstd != tc.zstd || !report.HasBlocker(BlockerDiskIncompatible) {
			t.Fatalf("%s: %+v", tc.message, report.Disk)
		}
	}
}

type fakeMigratorImgTool struct {
	info         fyrun.ImageInfo
	infoErr      error
	check        fyrun.ImageCheckResult
	checkErr     error
	convertErr   error
	convertFn    func(opts fyrun.ImgConvertOptions) error
	convertCalls int
}

func (f *fakeMigratorImgTool) Info(_ context.Context, _ string) (fyrun.ImageInfo, error) {
	if f.infoErr != nil {
		return fyrun.ImageInfo{}, f.infoErr
	}
	if f.info.Format == "" {
		return fyrun.ImageInfo{Format: "qcow2", VirtualSize: 128 << 30}, nil
	}
	return f.info, nil
}

func (f *fakeMigratorImgTool) Check(_ context.Context, _ string) (fyrun.ImageCheckResult, error) {
	if f.checkErr != nil {
		return fyrun.ImageCheckResult{}, f.checkErr
	}
	if !f.check.Valid && len(f.check.Errors) == 0 && f.check.Format == nil {
		fmtQcow2 := "qcow2"
		return fyrun.ImageCheckResult{Format: &fmtQcow2, Valid: true}, nil
	}
	return f.check, nil
}

func (f *fakeMigratorImgTool) Convert(_ context.Context, opts fyrun.ImgConvertOptions) error {
	f.convertCalls++
	if f.convertErr != nil {
		return f.convertErr
	}
	if f.convertFn != nil {
		return f.convertFn(opts)
	}
	raw, err := os.ReadFile(opts.Src)
	if err != nil {
		return err
	}
	return os.WriteFile(opts.Dst, encodeSimpleQCOW2(raw), 0o600)
}

func encodeSimpleQCOW2(raw []byte) []byte {
	const (
		bits       = uint32(16)
		cSize      = 1 << bits
		copiedFlag = uint64(1) << 63
	)
	clusters := (len(raw) + cSize - 1) / cSize
	buf := make([]byte, (3+clusters)*cSize)
	copy(buf[0:4], []byte{'Q', 'F', 'I', 0xfb})
	binary.BigEndian.PutUint32(buf[4:8], 3)
	binary.BigEndian.PutUint32(buf[20:24], bits)
	binary.BigEndian.PutUint64(buf[24:32], uint64(len(raw)))
	binary.BigEndian.PutUint32(buf[36:40], 1)
	binary.BigEndian.PutUint64(buf[40:48], cSize)
	binary.BigEndian.PutUint32(buf[100:104], 104)
	binary.BigEndian.PutUint64(buf[cSize:cSize+8], copiedFlag|uint64(2*cSize))
	for i := 0; i < clusters; i++ {
		l2EntryOff := 2*cSize + i*8
		binary.BigEndian.PutUint64(buf[l2EntryOff:l2EntryOff+8], copiedFlag|uint64((3+i)*cSize))
		copy(buf[(3+i)*cSize:], raw[i*cSize:min((i+1)*cSize, len(raw))])
	}
	return buf
}

type migrateTestAssets struct {
	ocDir      string
	liluDir    string
	vsmcDir    string
	customKext string
}

func prepareMigrateTestAssets(t *testing.T) migrateTestAssets {
	t.Helper()
	root := t.TempDir()
	ocDir := filepath.Join(root, "oc")
	for _, rel := range []string{
		"X64/EFI/BOOT/BOOTx64.efi",
		"X64/EFI/OC/OpenCore.efi",
		"X64/EFI/OC/Drivers/OpenRuntime.efi",
		"X64/EFI/OC/Drivers/OpenHfsPlus.efi",
		"X64/EFI/OC/Drivers/OpenCanopy.efi",
	} {
		dst := filepath.Join(ocDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, []byte("efi-"+filepath.Base(rel)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	makeKext := func(bundle, id, exe, dep string) string {
		dir := filepath.Join(root, "kexts", bundle)
		if err := os.MkdirAll(filepath.Join(dir, "Contents", "MacOS"), 0o755); err != nil {
			t.Fatal(err)
		}
		depXML := ""
		if dep != "" {
			depXML = "<key>OSBundleLibraries</key><dict><key>" + dep + "</key><string>1.0.0</string></dict>"
		}
		plist := `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict>` +
			`<key>CFBundleIdentifier</key><string>` + id + `</string>` +
			`<key>CFBundleExecutable</key><string>` + exe + `</string>` +
			depXML + `</dict></plist>`
		if err := os.WriteFile(filepath.Join(dir, "Contents", "Info.plist"), []byte(plist), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "Contents", "MacOS", exe), []byte{0xcf, 0xfa, 0xed, 0xfe, 1, 2, 3, 4}, 0o644); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	return migrateTestAssets{
		ocDir:      ocDir,
		liluDir:    makeKext("Lilu.kext", "as.vit9696.Lilu", "Lilu", ""),
		vsmcDir:    makeKext("VirtualSMC.kext", "as.vit9696.VirtualSMC", "VirtualSMC", "as.vit9696.Lilu"),
		customKext: makeKext("WhateverGreen.kext", "as.vit9696.WhateverGreen", "WhateverGreen", ""),
	}
}

func writeTestOpenCoreQCOW2(t *testing.T, dst string, opts opencore.BuildOptions) {
	t.Helper()
	rawPath := filepath.Join(t.TempDir(), "esp.raw")
	if opts.ImageSizeMiB == 0 {
		opts.ImageSizeMiB = 48
	}
	if err := (opencore.ESPAssembler{}).Build(opts, rawPath); err != nil {
		t.Fatalf("BuildESP: %v", err)
	}
	raw, err := os.ReadFile(rawPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, encodeSimpleQCOW2(raw), 0o600); err != nil {
		t.Fatal(err)
	}
}

func setupMigrationVM(t *testing.T, vmTomlExtra string, ocOpts opencore.BuildOptions) (registry.Store, string) {
	t.Helper()
	store := registry.Store{Dir: t.TempDir()}
	vmDir := t.TempDir()
	vmToml := `name = 'mac'
profile = 'q35-x86_64'
cpus = 4
memory_mib = 8192
disk = 'disk.qcow2'
[q35]
opencore = 'opencore.qcow2'
firmware_code = 'OVMF_CODE.fd'
firmware_vars = 'OVMF_VARS.fd'
` + vmTomlExtra
	if err := os.WriteFile(filepath.Join(vmDir, "vm.toml"), []byte(vmToml), 0o600); err != nil {
		t.Fatal(err)
	}
	// Minimal valid QCOW2 v3 header for system disk.
	diskHdr := make([]byte, 128)
	copy(diskHdr[0:4], []byte{'Q', 'F', 'I', 0xfb})
	binary.BigEndian.PutUint32(diskHdr[4:8], 3)
	binary.BigEndian.PutUint32(diskHdr[100:104], 105)
	if err := os.WriteFile(filepath.Join(vmDir, "disk.qcow2"), diskHdr, 0o600); err != nil {
		t.Fatal(err)
	}
	writeTestOpenCoreQCOW2(t, filepath.Join(vmDir, "opencore.qcow2"), ocOpts)
	return store, vmDir
}

func TestFyRunMigratorPreflightAndBlockers(t *testing.T) {
	assets := prepareMigrateTestAssets(t)
	smbios, err := opencore.GenerateSMBIOS("iMac20,1")
	if err != nil {
		t.Fatal(err)
	}
	smbios.ROM = "02:11:22:33:44:55"
	readyOC := opencore.BuildOptions{
		OpenCoreDir:        assets.ocDir,
		LiluKextPath:       assets.liluDir,
		VirtualSMCKextPath: assets.vsmcDir,
		SMBIOS:             smbios,
	}

	t.Run("active qemu.pid is hard blocker", func(t *testing.T) {
		store, vmDir := setupMigrationVM(t, "disk_controller = 'nvme'\n", readyOC)
		if err := os.WriteFile(filepath.Join(vmDir, "qemu.pid"), []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
			t.Fatal(err)
		}
		m := FyRunMigrator{Store: store, Img: &fakeMigratorImgTool{}}
		rep, err := m.Preflight(t.Context(), vmDir)
		if err != nil {
			t.Fatalf("Preflight: %v", err)
		}
		if rep.CanMigrate || !rep.HasBlocker(BlockerActiveQEMU) || rep.ActiveQEMUPID != os.Getpid() {
			t.Fatalf("unexpected report: %+v", rep)
		}
		if err := m.Migrate(t.Context(), vmDir, MigrateOptions{DiscardLegacySuspend: true}); !errors.Is(err, ErrMigrationBlocked) {
			t.Fatalf("Migrate = %v, want ErrMigrationBlocked", err)
		}
	})

	t.Run("active FyRun process is hard blocker", func(t *testing.T) {
		store, vmDir := setupMigrationVM(t, "disk_controller = 'nvme'\n", readyOC)
		pid := os.Getpid()
		createdAt, _ := host.ProcessCreateTime(uint32(pid))
		raw, _ := json.Marshal(fyrun.RuntimeState{PID: pid, CreatedAt: createdAt})
		if err := os.WriteFile(filepath.Join(vmDir, "fyrun.state.json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		m := FyRunMigrator{Store: store, Img: &fakeMigratorImgTool{}}
		rep, err := m.Preflight(t.Context(), vmDir)
		if err != nil {
			t.Fatalf("Preflight: %v", err)
		}
		if rep.CanMigrate || !rep.HasBlocker(BlockerFyRunRunning) || !rep.FyRunRunning {
			t.Fatalf("unexpected report: %+v", rep)
		}
	})

	t.Run("mid-install SATA VM is hard blocker", func(t *testing.T) {
		store, vmDir := setupMigrationVM(t, "storage_bus = 'sata'\ninstaller = 'install.img'\n", readyOC)
		m := FyRunMigrator{Store: store, Img: &fakeMigratorImgTool{}}
		rep, err := m.Preflight(t.Context(), vmDir)
		if err != nil {
			t.Fatalf("Preflight: %v", err)
		}
		if rep.CanMigrate || !rep.MidInstallSATA || !rep.HasBlocker(BlockerMidInstallSATA) {
			t.Fatalf("expected mid-install SATA blocker, got %+v", rep)
		}
		if err := m.Migrate(t.Context(), vmDir, MigrateOptions{UpgradeStorageBusNVMe: true}); !errors.Is(err, ErrMigrationBlocked) {
			t.Fatalf("Migrate(mid-install SATA) = %v, want ErrMigrationBlocked", err)
		}
	})

	t.Run("zstd QCOW2 disk and corrupt QCOW2 disk reported cleanly", func(t *testing.T) {
		store, vmDir := setupMigrationVM(t, "disk_controller = 'nvme'\n", readyOC)
		// Write QCOW2 v3 header with compression_type = 1 (zstd).
		zstdHdr := make([]byte, 128)
		copy(zstdHdr[0:4], []byte{'Q', 'F', 'I', 0xfb})
		binary.BigEndian.PutUint32(zstdHdr[4:8], 3)
		binary.BigEndian.PutUint64(zstdHdr[72:80], 1<<3)
		binary.BigEndian.PutUint32(zstdHdr[100:104], 105)
		zstdHdr[104] = 1
		if err := os.WriteFile(filepath.Join(vmDir, "disk.qcow2"), zstdHdr, 0o600); err != nil {
			t.Fatal(err)
		}
		m := FyRunMigrator{Store: store, Img: &fakeMigratorImgTool{}}
		rep, err := m.Preflight(t.Context(), vmDir)
		if err != nil {
			t.Fatalf("Preflight(zstd): %v", err)
		}
		if rep.CanMigrate || !rep.HasBlocker(BlockerDiskIncompatible) || !rep.Disk.IncompatibleZstd || rep.Disk.Compatible {
			t.Fatalf("expected zstd disk incompatibility, got %+v", rep)
		}

		// Also verify corrupt check report.
		fmtQ := "qcow2"
		mCorrupt := FyRunMigrator{
			Store: store,
			Img: &fakeMigratorImgTool{
				check: fyrun.ImageCheckResult{Format: &fmtQ, Valid: false, Errors: []string{"corrupt L2 table"}},
			},
		}
		rep2, err := mCorrupt.Preflight(t.Context(), vmDir)
		if err != nil {
			t.Fatalf("Preflight(corrupt): %v", err)
		}
		if rep2.CanMigrate || !rep2.HasBlocker(BlockerDiskIncompatible) || rep2.Disk.Valid {
			t.Fatalf("expected corrupt disk blocker, got %+v", rep2)
		}
	})

	t.Run("custom EFI refused and never overwritten", func(t *testing.T) {
		customOC := opencore.BuildOptions{
			OpenCoreDir: assets.ocDir,
			ExtraKexts:  []opencore.KextSpec{{Path: assets.customKext}},
			SMBIOS:      smbios,
		}
		store, vmDir := setupMigrationVM(t, "disk_controller = 'nvme'\n", customOC)
		ocPath := filepath.Join(vmDir, "opencore.qcow2")
		origBytes, err := os.ReadFile(ocPath)
		if err != nil {
			t.Fatal(err)
		}
		m := FyRunMigrator{
			Store: store,
			Img:   &fakeMigratorImgTool{},
			UpgradeOpts: opencore.UpgradeOptions{
				OpenCoreDir:        assets.ocDir,
				LiluKextPath:       assets.liluDir,
				VirtualSMCKextPath: assets.vsmcDir,
				ImageSizeMiB:       48,
			},
		}
		rep, err := m.Preflight(t.Context(), vmDir)
		if err != nil {
			t.Fatalf("Preflight(custom): %v", err)
		}
		if rep.CanMigrate || rep.OpenCoreState != OpenCoreStateCustomEFI || !rep.HasBlocker(BlockerCustomOpenCore) {
			t.Fatalf("expected custom_efi blocker, got %+v", rep)
		}
		if err := m.Migrate(t.Context(), vmDir, MigrateOptions{}); !errors.Is(err, ErrMigrationBlocked) {
			t.Fatalf("Migrate(custom) = %v, want ErrMigrationBlocked", err)
		}
		afterBytes, err := os.ReadFile(ocPath)
		if err != nil || !bytes.Equal(origBytes, afterBytes) {
			t.Fatal("custom EFI was modified despite refusal")
		}
		if _, err := os.Stat(filepath.Join(vmDir, OpenCorePreFyRunBackupName)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("backup should not be created when migration is blocked: %v", err)
		}
	})
}

func TestFyRunMigratorLegacySuspendRequiresExplicitDiscard(t *testing.T) {
	assets := prepareMigrateTestAssets(t)
	smbios, _ := opencore.GenerateSMBIOS("iMac20,1")
	smbios.ROM = "02:11:22:33:44:55"
	readyOC := opencore.BuildOptions{
		OpenCoreDir:        assets.ocDir,
		LiluKextPath:       assets.liluDir,
		VirtualSMCKextPath: assets.vsmcDir,
		SMBIOS:             smbios,
	}

	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, vmDir string)
		check func(t *testing.T, vmDir string)
	}{
		{
			name: "go_suspend_format",
			setup: func(t *testing.T, vmDir string) {
				if err := os.WriteFile(filepath.Join(vmDir, "suspend.vmstate"), []byte("vmstate"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(vmDir, "suspend.json"), []byte(`{"schema_version":2}`), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			check: func(t *testing.T, vmDir string) {
				for _, f := range []string{"suspend.vmstate", "suspend.json"} {
					if _, err := os.Lstat(filepath.Join(vmDir, f)); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("%s still exists after explicit discard: %v", f, err)
					}
				}
			},
		},
		{
			name: "ctl_suspend_format",
			setup: func(t *testing.T, vmDir string) {
				if err := os.Mkdir(filepath.Join(vmDir, "suspended"), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(vmDir, "suspended", "ram.bin"), []byte("ram"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(filepath.Join(vmDir, "suspended.part"), 0o700); err != nil {
					t.Fatal(err)
				}
			},
			check: func(t *testing.T, vmDir string) {
				for _, f := range []string{"suspended", "suspended.part"} {
					if _, err := os.Lstat(filepath.Join(vmDir, f)); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("%s still exists after explicit discard: %v", f, err)
					}
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, vmDir := setupMigrationVM(t, "disk_controller = 'nvme'\n", readyOC)
			tc.setup(t, vmDir)
			m := FyRunMigrator{Store: store, Img: &fakeMigratorImgTool{}}

			// Preflight is read-only and marks legacy suspend as acknowledgeable blocker.
			rep, err := m.Preflight(t.Context(), vmDir)
			if err != nil {
				t.Fatalf("Preflight: %v", err)
			}
			if !rep.LegacySuspend || !rep.HasBlocker(BlockerLegacySuspend) || !rep.CanMigrate || rep.Ready {
				t.Fatalf("unexpected preflight report: %+v", rep)
			}
			if len(rep.Blockers[0].Choices) < 2 {
				t.Fatalf("expected explicit user choices for legacy suspend, got %+v", rep.Blockers)
			}

			// Migrate WITHOUT DiscardLegacySuspend MUST refuse and keep files untouched.
			if err := m.Migrate(t.Context(), vmDir, MigrateOptions{DiscardLegacySuspend: false}); !errors.Is(err, ErrLegacySuspendNotConfirmed) {
				t.Fatalf("Migrate without confirmation = %v, want ErrLegacySuspendNotConfirmed", err)
			}
			st, err := m.Guard.Inspect(vmDir)
			if err != nil || !st.Suspended() {
				t.Fatalf("legacy suspend must NEVER be auto-deleted on unconfirmed migrate: st=%+v err=%v", st, err)
			}

			// Migrate WITH explicit DiscardLegacySuspend removes markers cleanly.
			if err := m.Migrate(t.Context(), vmDir, MigrateOptions{DiscardLegacySuspend: true}); err != nil {
				t.Fatalf("Migrate with DiscardLegacySuspend=true: %v", err)
			}
			tc.check(t, vmDir)
			repAfter, err := m.Preflight(t.Context(), vmDir)
			if err != nil || !repAfter.Ready || repAfter.LegacySuspend {
				t.Fatalf("expected Ready after discard, got %+v (err=%v)", repAfter, err)
			}
		})
	}
}

func TestFyRunMigratorUpgradeRetryIdempotencyBackupPreservationAndRollback(t *testing.T) {
	assets := prepareMigrateTestAssets(t)
	smbios, err := opencore.GenerateSMBIOS("iMacPro1,1")
	if err != nil {
		t.Fatal(err)
	}
	smbios.ROM = "AA:BB:CC:DD:EE:FF"

	// Standard OpenCore WITHOUT Lilu/VirtualSMC + SATA storage_bus.
	legacyOC := opencore.BuildOptions{
		OpenCoreDir: assets.ocDir,
		SMBIOS:      smbios,
		GuestLang:   "zh-Hans:252",
		BootArgs:    "keepsyms=1 -v",
	}
	store, vmDir := setupMigrationVM(t, "storage_bus = 'sata'\n", legacyOC)
	ocPath := filepath.Join(vmDir, "opencore.qcow2")
	backupPath := filepath.Join(vmDir, OpenCorePreFyRunBackupName)
	origOCBytes, err := os.ReadFile(ocPath)
	if err != nil {
		t.Fatal(err)
	}

	imgFake := &fakeMigratorImgTool{}
	m := FyRunMigrator{
		Store: store,
		Img:   imgFake,
		UpgradeOpts: opencore.UpgradeOptions{
			OpenCoreDir:        assets.ocDir,
			LiluKextPath:       assets.liluDir,
			VirtualSMCKextPath: assets.vsmcDir,
			ImageSizeMiB:       48,
		},
	}

	// 1. Preflight reports needs_upgrade + needs_storage_bus_nvme and creates no files.
	rep, err := m.Preflight(t.Context(), vmDir)
	if err != nil {
		t.Fatalf("Preflight: %v", err)
	}
	if !rep.CanMigrate || rep.Ready || rep.OpenCoreState != OpenCoreStateNeedsUpgrade || !rep.NeedsStorageBusNVMe {
		t.Fatalf("unexpected preflight report: %+v", rep)
	}
	if _, err := os.Stat(backupPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Preflight must be read-only (found backup %s)", backupPath)
	}

	// 2. Simulate failed first attempt (Convert error): backup created, original opencore.qcow2 untouched!
	imgFake.convertErr = errors.New("simulated convert failure")
	if err := m.Migrate(t.Context(), vmDir, MigrateOptions{UpgradeStorageBusNVMe: true}); err == nil {
		t.Fatal("expected error on simulated convert failure")
	}
	gotOCAfterFail, err := os.ReadFile(ocPath)
	if err != nil || !bytes.Equal(origOCBytes, gotOCAfterFail) {
		t.Fatal("opencore.qcow2 was modified despite convert failure")
	}
	gotBackup1, err := os.ReadFile(backupPath)
	if err != nil || !bytes.Equal(origOCBytes, gotBackup1) {
		t.Fatal("backup must match original pre-migration opencore.qcow2")
	}
	// Verify storage_bus was NOT mutated when OpenCore upgrade failed.
	cfgAfterFail, err := registry.ReadVMConfig(vmDir)
	if err != nil || cfgAfterFail.Table("q35")["storage_bus"] != "sata" {
		t.Fatalf("vm.toml should remain untouched on failed migrate: %+v (err=%v)", cfgAfterFail, err)
	}

	// 3. Retry succeeds: backup is NOT clobbered, opencore.qcow2 upgraded & verified, storage_bus -> nvme.
	imgFake.convertErr = nil
	if err := m.Migrate(t.Context(), vmDir, MigrateOptions{UpgradeStorageBusNVMe: true}); err != nil {
		t.Fatalf("Migrate(retry): %v", err)
	}
	upStatus, err := (opencore.ESPAssembler{}).Inspect(ocPath)
	if err != nil || !upStatus.Ready || upStatus.Classification != opencore.EFIClassStandard {
		t.Fatalf("upgraded OpenCore status = (%+v, %v), want standard+ready", upStatus, err)
	}
	cfgBytes, err := opencore.ReadConfigPlist(ocPath)
	if err != nil {
		t.Fatal(err)
	}
	if gotID, ok := opencore.ReadSMBIOS(cfgBytes); !ok || gotID != smbios {
		t.Fatalf("SMBIOS not preserved: got=%+v want=%+v", gotID, smbios)
	}
	if gotLang, ok := opencore.ReadPrevLang(cfgBytes); !ok || gotLang != "zh-Hans:252" {
		t.Fatalf("GuestLang not preserved: got=(%q, %v)", gotLang, ok)
	}
	gotCfg, err := registry.ReadVMConfig(vmDir)
	if err != nil {
		t.Fatal(err)
	}
	if gotCfg.Table("q35")["disk_controller"] != "nvme" || gotCfg.Table("q35")["storage_bus"] != "nvme" {
		t.Fatalf("expected NVMe controller in vm.toml, got %+v", gotCfg.Table("q35"))
	}
	gotBackup2, err := os.ReadFile(backupPath)
	if err != nil || !bytes.Equal(origOCBytes, gotBackup2) {
		t.Fatal("backup was clobbered during retry")
	}

	// 4. Second Migrate call is idempotent no-op (no extra Convert calls, backup untouched).
	convertsBefore := imgFake.convertCalls
	if err := m.Migrate(t.Context(), vmDir, MigrateOptions{UpgradeStorageBusNVMe: true}); err != nil {
		t.Fatalf("Migrate(idempotent): %v", err)
	}
	if imgFake.convertCalls != convertsBefore {
		t.Fatalf("idempotent Migrate unexpectedly re-converted OpenCore (%d -> %d)", convertsBefore, imgFake.convertCalls)
	}

	// 5. Simulate an explicit retry against a different standard EFI when backup already exists:
	// original pre-migration backup MUST NEVER be overwritten!
	altOC := opencore.BuildOptions{
		OpenCoreDir: assets.ocDir,
		SMBIOS:      smbios,
		GuestLang:   "en-US:0",
	}
	writeTestOpenCoreQCOW2(t, ocPath, altOC)
	if err := m.Migrate(t.Context(), vmDir, MigrateOptions{}); err != nil {
		t.Fatalf("Migrate(second standard upgrade): %v", err)
	}
	gotBackup3, err := os.ReadFile(backupPath)
	if err != nil || !bytes.Equal(origOCBytes, gotBackup3) {
		t.Fatal("original pre-migration backup was clobbered on subsequent upgrade!")
	}

	// 6. Rollback restores original opencore.pre-fyrun.qcow2 atomically.
	if err := m.Rollback(t.Context(), vmDir); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	restoredBytes, err := os.ReadFile(ocPath)
	if err != nil || !bytes.Equal(origOCBytes, restoredBytes) {
		t.Fatal("Rollback did not restore exact original opencore.qcow2 bytes")
	}
	restoredSt, err := (opencore.ESPAssembler{}).Inspect(ocPath)
	if err != nil || restoredSt.Ready || !restoredSt.CanAutoUpgrade {
		t.Fatalf("restored OpenCore should match pre-migration legacy image: %+v (err=%v)", restoredSt, err)
	}

	// 7. Rollback fails cleanly when backup is missing, and blocks when FyRun is live.
	if err := m.Rollback(t.Context(), t.TempDir()); !errors.Is(err, ErrOpenCoreBackupMissing) {
		t.Fatalf("Rollback(missing backup) = %v, want ErrOpenCoreBackupMissing", err)
	}
	pid := os.Getpid()
	createdAt, _ := host.ProcessCreateTime(uint32(pid))
	rawState, _ := json.Marshal(fyrun.RuntimeState{PID: pid, CreatedAt: createdAt})
	if err := os.WriteFile(filepath.Join(vmDir, "fyrun.state.json"), rawState, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.Rollback(t.Context(), vmDir); !errors.Is(err, startprep.ErrFyRunRunning) {
		t.Fatalf("Rollback(running FyRun) = %v, want ErrFyRunRunning", err)
	}
}

func TestFyRunMigratorStorageBusNotChangedUnlessExplicitlyRequested(t *testing.T) {
	assets := prepareMigrateTestAssets(t)
	smbios, _ := opencore.GenerateSMBIOS("iMac20,1")
	smbios.ROM = "02:11:22:33:44:55"
	readyOC := opencore.BuildOptions{
		OpenCoreDir:        assets.ocDir,
		LiluKextPath:       assets.liluDir,
		VirtualSMCKextPath: assets.vsmcDir,
		SMBIOS:             smbios,
	}
	store, vmDir := setupMigrationVM(t, "storage_bus = 'sata'\n", readyOC)
	m := FyRunMigrator{Store: store, Img: &fakeMigratorImgTool{}}

	if err := m.Migrate(t.Context(), vmDir, MigrateOptions{UpgradeStorageBusNVMe: false}); err != nil {
		t.Fatalf("Migrate(UpgradeStorageBusNVMe=false): %v", err)
	}
	cfg, err := registry.ReadVMConfig(vmDir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Table("q35")["storage_bus"] != "sata" || cfg.Table("q35")["disk_controller"] != nil {
		t.Fatalf("storage_bus was modified without explicit request: %+v", cfg.Table("q35"))
	}
	if err := m.Migrate(t.Context(), vmDir, MigrateOptions{UpgradeStorageBusNVMe: true}); err != nil {
		t.Fatalf("Migrate(UpgradeStorageBusNVMe=true): %v", err)
	}
	cfg, err = registry.ReadVMConfig(vmDir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(cfg.Table("q35")["disk_controller"].(string), "nvme") {
		t.Fatalf("expected disk_controller=nvme, got %+v", cfg.Table("q35"))
	}
}
