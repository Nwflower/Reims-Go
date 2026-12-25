package wsldriver

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/driver"
)

func TestWSLSnapshotCloneAndDefaultUserBootstrap(t *testing.T) {
	ctx := context.Background()
	dataRoot := t.TempDir()
	fake := newFakeWSL(
		DistroEntry{Name: "Ubuntu-Default", Default: true, State: "stopped", Version: 2},
	)

	drv := Options{
		DataRoot:  func() string { return dataRoot },
		Commander: fake,
		Lxss:      fake,
	}.NewDriver()
	defer drv.Close()

	rootfs := filepath.Join(t.TempDir(), "alpine.tar.gz")
	if err := os.WriteFile(rootfs, []byte("tarball"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Create using alias "rootfs" AND default_user to verify both alias support and bootstrap.
	if err := drv.Create(ctx, driver.CreateRequest{
		Name: "reims-dev",
		Options: map[string]any{
			"rootfs":       rootfs,
			"distro":       "alpine",
			"default_user": "devuser",
		},
	}, io.Discard, io.Discard); err != nil {
		t.Fatalf("Create: %v", err)
	}

	foundBootstrap := false
	for _, call := range fake.calls {
		if len(call) >= 6 && call[0] == "-d" && call[1] == "reims-dev" && call[2] == "-u" && call[3] == "root" {
			foundBootstrap = true
		}
	}
	if !foundBootstrap {
		t.Fatalf("expected default_user bootstrap command, calls=%v", fake.calls)
	}

	// Unmanaged default host distro must refuse snapshot and clone.
	if err := drv.RunSnapshot(ctx, "Ubuntu-Default", "create", "s1", io.Discard, io.Discard); err == nil {
		t.Fatal("expected snapshot create on unmanaged default distro to fail")
	}
	if _, err := drv.CloneCoWWithInfo(ctx, "Ubuntu-Default", "clone-bad", io.Discard, io.Discard); err == nil {
		t.Fatal("expected clone on unmanaged default distro to fail")
	}

	// Snapshot create -> list -> restore -> delete on stopped managed distro.
	if err := drv.RunSnapshot(ctx, "reims-dev", "create", "clean-base", io.Discard, io.Discard); err != nil {
		t.Fatalf("snapshot create: %v", err)
	}
	snaps, err := drv.ListSnapshots(ctx, "reims-dev")
	if err != nil || len(snaps) != 1 || snaps[0].Name != "clean-base" || snaps[0].VMStateBytes <= 0 {
		t.Fatalf("ListSnapshots = %+v, err=%v", snaps, err)
	}

	// Running distro must be rejected for snapshot restore and clone.
	if _, err := drv.Start(ctx, driver.StartRequest{Ref: driver.VMRef{DriverID: drv.ID(), Name: "reims-dev"}}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := drv.RunSnapshot(ctx, "reims-dev", "restore", "clean-base", io.Discard, io.Discard); err == nil {
		t.Fatal("expected snapshot restore while running to fail")
	}
	if _, err := drv.CloneCoWWithInfo(ctx, "reims-dev", "reims-dev-2", io.Discard, io.Discard); err == nil {
		t.Fatal("expected clone while running to fail")
	}
	if err := drv.Stop(ctx, "reims-dev", false, io.Discard, io.Discard); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	if err := drv.RunSnapshot(ctx, "reims-dev", "restore", "clean-base", io.Discard, io.Discard); err != nil {
		t.Fatalf("snapshot restore: %v", err)
	}

	// Clone stopped managed distro into sibling directory under vms/wsl.
	cloned, err := drv.CloneCoWWithInfo(ctx, "reims-dev", "reims-dev-clone", io.Discard, io.Discard)
	if err != nil {
		t.Fatalf("CloneCoWWithInfo: %v", err)
	}
	wantDir := filepath.Join(dataRoot, "vms", "wsl", "reims-dev-clone")
	if !strings.EqualFold(cloned.Directory, wantDir) {
		t.Fatalf("clone dir = %q, want %q", cloned.Directory, wantDir)
	}
	if gotOwner := driver.ReadOwnerDriver(wantDir); gotOwner != drv.ID() {
		t.Fatalf("clone owner = %q, want %q", gotOwner, drv.ID())
	}

	if err := drv.RunSnapshot(ctx, "reims-dev", "delete", "clean-base", io.Discard, io.Discard); err != nil {
		t.Fatalf("snapshot delete: %v", err)
	}
	snaps, err = drv.ListSnapshots(ctx, "reims-dev")
	if err != nil || len(snaps) != 0 {
		t.Fatalf("expected 0 snapshots after delete, got %+v (err=%v)", snaps, err)
	}
}
