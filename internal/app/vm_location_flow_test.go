package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/macos/reims"
)

func TestConfigVMsRoot(t *testing.T) {
	cfg := config.Config{DataRoot: "/data/reims"}
	if got := cfg.VMsRoot(); got != filepath.Join("/data/reims", "data", "reims-ctl", "vms") {
		t.Fatalf("default VMsRoot = %q", got)
	}
	cfg.VMsDir = "/mnt/bigdisk/vms"
	if got := cfg.VMsRoot(); got != "/mnt/bigdisk/vms" {
		t.Fatalf("custom VMsRoot = %q", got)
	}
}

func TestMoveVMDirectoryFilesUpdatesRegistry(t *testing.T) {
	dataRoot := t.TempDir()
	srcRoot := filepath.Join(dataRoot, "data", "reims-ctl", "vms")
	dstRoot := filepath.Join(t.TempDir(), "custom-vms")
	if err := os.MkdirAll(dstRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(srcRoot, "windows", "winvm")
	if err := os.MkdirAll(filepath.Join(src, "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "linux-vm.json"), []byte(`{"family":"windows"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "vm.toml"), []byte("name = 'winvm'\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "logs", "qemu.log"), []byte("boot ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := reims.RegisterVMDirectory(dataRoot, src); err != nil {
		t.Fatal(err)
	}

	a := &App{cfg: &config.Config{DataRoot: dataRoot}}
	plan, err := a.planVMsDirMigration(*a.cfg, []driver.VMInfo{{Name: "winvm", Directory: src}}, dstRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan) != 1 {
		t.Fatalf("plan = %+v, want 1 move", plan)
	}
	wantDest := filepath.Join(dstRoot, "windows", "winvm")
	if plan[0].to != wantDest {
		t.Fatalf("dest = %q, want %q (family subdir preserved)", plan[0].to, wantDest)
	}
	if err := moveVMDirectoryFiles(dataRoot, plan[0].name, plan[0].from, plan[0].to); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(wantDest, "logs", "qemu.log")); err != nil {
		t.Fatalf("moved file missing: %v", err)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatalf("source dir still exists: %v", err)
	}
	registered, err := reims.ListRegisteredVMs(dataRoot)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, vm := range registered {
		if vm.Name == "winvm" {
			found = true
			if vm.Directory != wantDest {
				t.Fatalf("registry dir = %q, want %q", vm.Directory, wantDest)
			}
		}
	}
	if !found {
		t.Fatal("winvm not found in registry after move")
	}
}

func TestValidateVMsDirRejectsBadPaths(t *testing.T) {
	if err := validateVMsDir("relative/path"); err == nil {
		t.Fatal("expected error for relative path")
	}
	if err := validateVMsDir("/"); err == nil {
		t.Fatal("expected error for root path")
	}
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	if err := validateVMsDir(missing); err == nil {
		t.Fatal("expected error for missing path")
	}
	if err := validateVMsDir(t.TempDir()); err != nil {
		t.Fatalf("valid temp dir rejected: %v", err)
	}
}
