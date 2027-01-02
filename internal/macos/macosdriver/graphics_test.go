package macosdriver

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/macos/opencore"
	"github.com/Nwflower/reims-go/pkg/drivertest/graphics"
)

func TestFyRunGraphicsSync(t *testing.T) {
	a := prepareMigrateTestAssets(t)
	root := t.TempDir()
	exe := filepath.Join(root, "bin", "fyrun.exe")
	img := &fakeMigratorImgTool{}
	opts := opencore.BuildOptions{OpenCoreDir: a.ocDir, LiluKextPath: a.liluDir, VirtualSMCKextPath: a.vsmcDir}
	store, dir := setupMigrationVM(t, "disk_controller = 'nvme'\n", opts)
	m := FyRunMigrator{Store: store, Img: img, FyRunExe: exe}
	path := filepath.Join(dir, "opencore.qcow2")
	hash := func(file string) [32]byte {
		t.Helper()
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return sha256.Sum256(data)
	}
	orig := hash(path)
	ctx := t.Context()
	if err := m.Migrate(ctx, dir, MigrateOptions{}); err == nil || !strings.Contains(err.Error(), "x86 guest drivers") {
		t.Fatalf("missing runtime: %v", err)
	}
	graphics.Write(t, root, "v1")
	report := func() MigrationReport {
		t.Helper()
		r, err := m.Preflight(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	r := report()
	if !r.OpenCoreStatus.Ready || r.Ready || !r.CanMigrate {
		t.Fatalf("missing drivers: %+v", r)
	}
	if err := m.Migrate(ctx, dir, MigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	if !report().Ready || hash(r.OpenCoreBackupPath) != orig {
		t.Fatal("migration failed to preserve original")
	}
	v1 := hash(path)
	graphics.Write(t, root, "v2")
	r = report()
	if r.Ready {
		t.Fatal("stale graphics considered ready")
	}
	img.convertErr = errors.New("test convert failed")
	if err := m.syncFyRunGraphicsLocked(ctx, r); !errors.Is(err, img.convertErr) || hash(path) != v1 {
		t.Fatalf("failed conversion changed source: %v", err)
	}
	img.convertErr = nil
	if err := m.syncFyRunGraphicsLocked(ctx, r); err != nil {
		t.Fatal(err)
	}
	if !report().Ready || hash(path) == v1 || hash(filepath.Join(dir, "opencore.pre-graphics.qcow2")) != v1 || hash(r.OpenCoreBackupPath) != orig {
		t.Fatal("unexpected boot synchronization or backups")
	}
	count := img.convertCalls
	if err := m.syncFyRunGraphicsLocked(ctx, report()); err != nil || img.convertCalls != count {
		t.Fatalf("unchanged image rewritten: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "share/x86/Graft.kext/Contents/MacOS/Graft"), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Preflight(ctx, dir); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("tampered driver: %v", err)
	}
}

func TestGraphicsMigrationPreservesUnrelatedEntries(t *testing.T) {
	a := prepareMigrateTestAssets(t)
	root := t.TempDir()
	exe := filepath.Join(root, "bin", "fyrun.exe")
	graphics.Write(t, root, "old")
	specs, err := opencore.FyRunGraphics(exe)
	if err != nil {
		t.Fatal(err)
	}
	opts := opencore.BuildOptions{OpenCoreDir: a.ocDir, LiluKextPath: a.liluDir, VirtualSMCKextPath: a.vsmcDir, ExtraKexts: specs}
	for _, name := range []string{"ReimsWiFi", "ReimsGraphicsLoader", "ReimsVGPU", "AppleParavirtGPULoader", "RgfxIOGraphicsFamilyBridge", "RgfxAppleGraphicsDeviceControlBridge"} {
		dir := filepath.Join(root, name+".kext")
		if err := os.MkdirAll(filepath.Join(dir, "Contents"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "Contents/Info.plist"), []byte("<plist><dict><key>CFBundleIdentifier</key><string>test."+name+"</string></dict></plist>"), 0600); err != nil {
			t.Fatal(err)
		}
		opts.ExtraKexts = append(opts.ExtraKexts, opencore.KextSpec{Path: dir})
	}
	store, dir := setupMigrationVM(t, "disk_controller = 'nvme'\n", opts)
	m := FyRunMigrator{Store: store, Img: &fakeMigratorImgTool{}, FyRunExe: exe}
	graphics.Write(t, root, "current")
	if err := m.Migrate(t.Context(), dir, MigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	cfg, err := opencore.ReadConfigPlist(filepath.Join(dir, "opencore.qcow2"))
	if err != nil || !strings.Contains(string(cfg), "ReimsWiFi.kext") || strings.Contains(string(cfg), "Bridge.kext") || strings.Contains(string(cfg), "Loader.kext") || strings.Contains(string(cfg), "ReimsVGPU.kext") {
		t.Fatalf("unexpected migrated entries: %v", err)
	}
}

func TestCustomEFIWithVirtualSMCIsNeverRewritten(t *testing.T) {
	a := prepareMigrateTestAssets(t)
	root := t.TempDir()
	graphics.Write(t, root, "new")
	opts := opencore.BuildOptions{OpenCoreDir: a.ocDir, LiluKextPath: a.liluDir, VirtualSMCKextPath: a.vsmcDir, ExtraKexts: []opencore.KextSpec{{Path: a.customKext}}}
	store, dir := setupMigrationVM(t, "disk_controller = 'nvme'\n", opts)
	img := &fakeMigratorImgTool{}
	m := FyRunMigrator{Store: store, Img: img, FyRunExe: filepath.Join(root, "bin", "fyrun.exe")}
	if err := m.Migrate(context.Background(), dir, MigrateOptions{}); !errors.Is(err, ErrMigrationBlocked) || !strings.Contains(err.Error(), "share/x86/set.toml") || img.convertCalls != 0 {
		t.Fatalf("custom EFI: %v", err)
	}
}
