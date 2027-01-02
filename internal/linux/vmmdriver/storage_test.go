package vmmdriver

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/driver"
)

func TestVMMAutoCloudInitSnapshotAndClone(t *testing.T) {
	ctx := context.Background()
	dataRoot := t.TempDir()
	assets := t.TempDir()
	kernel := filepath.Join(assets, "vmlinuz")
	srcDisk := filepath.Join(assets, "ubuntu.raw")

	if err := os.WriteFile(kernel, []byte("kernel-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	initialDisk := bytes.Repeat([]byte("A"), 4096)
	if err := os.WriteFile(srcDisk, initialDisk, 0o644); err != nil {
		t.Fatal(err)
	}

	drv := Options{
		DataRoot: func() string { return dataRoot },
	}.NewDriver()
	defer drv.Close()

	// Create with disk + network and NO explicit cloud-init: should auto-generate seed.
	if err := drv.Create(ctx, driver.CreateRequest{
		Name: "ubuntu-vm",
		Options: map[string]any{
			"kernel":             kernel,
			"disk":               srcDisk,
			"distro":             "ubuntu",
			"net_enabled":        true,
			"ssh_authorized_key": "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAITestKeyAutoCI test@host",
		},
	}, io.Discard, io.Discard); err != nil {
		t.Fatalf("Create: %v", err)
	}

	vmDir := filepath.Join(dataRoot, "vms", "linux-fyrun", "ubuntu-vm")
	cfg, err := drv.readConfig(vmDir, "ubuntu-vm")
	if err != nil {
		t.Fatalf("readConfig: %v", err)
	}
	if cfg.SSHUser != "ubuntu" || cfg.CloudInit == nil || cfg.CloudInit.UserData == "" || cfg.CloudInit.MetaData == "" {
		t.Fatalf("expected auto cloud-init and default ssh_user, got %+v", cfg)
	}

	// Create snapshot -> mutate disk -> restore snapshot -> verify original bytes restored.
	if err := drv.RunSnapshot(ctx, "ubuntu-vm", "create", "fresh", io.Discard, io.Discard); err != nil {
		t.Fatalf("snapshot create: %v", err)
	}
	snaps, err := drv.ListSnapshots(ctx, "ubuntu-vm")
	if err != nil || len(snaps) != 1 || snaps[0].Name != "fresh" || snaps[0].VMStateBytes != 4096 {
		t.Fatalf("ListSnapshots = %+v, err=%v", snaps, err)
	}

	mutated := bytes.Repeat([]byte("Z"), 4096)
	if err := os.WriteFile(srcDisk, mutated, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := drv.RunSnapshot(ctx, "ubuntu-vm", "restore", "fresh", io.Discard, io.Discard); err != nil {
		t.Fatalf("snapshot restore: %v", err)
	}
	restoredBytes, err := os.ReadFile(srcDisk)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(restoredBytes, initialDisk) {
		t.Fatal("disk bytes were not restored to snapshot content")
	}

	// Offline clone produces isolated disk + updated cloud-init meta-data under vms/linux-fyrun/<clone>.
	cloned, err := drv.CloneCoWWithInfo(ctx, "ubuntu-vm", "ubuntu-clone", io.Discard, io.Discard)
	if err != nil {
		t.Fatalf("CloneCoWWithInfo: %v", err)
	}
	cloneDir := filepath.Join(dataRoot, "vms", "linux-fyrun", "ubuntu-clone")
	if !strings.EqualFold(cloned.Directory, cloneDir) {
		t.Fatalf("clone dir = %q, want %q", cloned.Directory, cloneDir)
	}
	cloneCfg, err := drv.readConfig(cloneDir, "ubuntu-clone")
	if err != nil {
		t.Fatalf("read clone config: %v", err)
	}
	if !isPathWithinRoot(cloneCfg.Disks[0].Path, cloneDir) {
		t.Fatalf("expected cloned disk inside %q, got %q", cloneDir, cloneCfg.Disks[0].Path)
	}
	if cloneCfg.CloudInit == nil || !isPathWithinRoot(cloneCfg.CloudInit.MetaData, cloneDir) {
		t.Fatalf("expected cloned cloud-init inside %q, got %+v", cloneDir, cloneCfg.CloudInit)
	}
	mdRaw, err := os.ReadFile(cloneCfg.CloudInit.MetaData)
	if err != nil || !strings.Contains(string(mdRaw), "local-hostname: ubuntu-clone") {
		t.Fatalf("unexpected cloned meta-data: %q (err=%v)", string(mdRaw), err)
	}

	// Delete snapshot.
	if err := drv.RunSnapshot(ctx, "ubuntu-vm", "delete", "fresh", io.Discard, io.Discard); err != nil {
		t.Fatalf("snapshot delete: %v", err)
	}
	snaps, err = drv.ListSnapshots(ctx, "ubuntu-vm")
	if err != nil || len(snaps) != 0 {
		t.Fatalf("expected 0 snapshots after delete, got %+v", snaps)
	}
}
