package wsldriver

import (
	"context"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/executil"
)

// TestRealAlpineWSLLifecycleEndToEnd imports the official Alpine 3.25.1 minirootfs
// under an isolated temporary name, starts it, executes a command inside WSL2,
// stops it, deletes it cleanly, and verifies pre-existing host distros remain untouched.
func TestRealAlpineWSLLifecycleEndToEnd(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("real WSL E2E requires Windows")
	}
	if os.Getenv("REIMS_REAL_WSL_E2E") != "1" {
		t.Skip("set REIMS_REAL_WSL_E2E=1 to run real Windows WSL2 import/start/exec/delete E2E")
	}
	rootfs := strings.TrimSpace(os.Getenv("REIMS_ALPINE_ROOTFS"))
	if rootfs == "" {
		t.Skip("set REIMS_ALPINE_ROOTFS to the local Alpine minirootfs tarball path")
	}
	if _, err := os.Stat(rootfs); err != nil {
		t.Skipf("Alpine minirootfs not available at %s: %v", rootfs, err)
	}

	dataRoot := t.TempDir()
	drv := Options{
		DataRoot: func() string { return dataRoot },
	}.NewDriver()
	defer drv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	// Snapshot pre-existing distros so we can verify none were modified or removed.
	beforeList, err := drv.List(ctx)
	if err != nil {
		t.Fatalf("List before: %v", err)
	}
	beforeNames := make(map[string]string, len(beforeList))
	for _, vm := range beforeList {
		beforeNames[vm.Name] = vm.State
	}

	name := fmt.Sprintf("reims-e2e-alpine-%d", os.Getpid())
	cloneName := name + "-clone"
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanCancel()
		_ = drv.Delete(cleanCtx, cloneName, false, io.Discard, io.Discard)
		_ = drv.Delete(cleanCtx, name, false, io.Discard, io.Discard)
		drv.Close()
	})

	t0 := time.Now()
	if err := drv.Create(ctx, driver.CreateRequest{
		Name: name,
		Options: map[string]any{
			"rootfs_path":  rootfs,
			"distro":       "alpine",
			"wsl_version":  2,
			"default_user": "reimsdev",
		},
	}, io.Discard, io.Discard); err != nil {
		t.Fatalf("Create WSL distro %q: %v", name, err)
	}
	t.Logf("Imported %q via wsldriver (with default_user=reimsdev) in %s", name, time.Since(t0).Round(time.Millisecond))

	info, err := drv.Show(ctx, name)
	if err != nil {
		t.Fatalf("Show after Create: %v", err)
	}
	if info.State != "stopped" {
		t.Fatalf("expected stopped state right after Create, got %q", info.State)
	}

	if _, err := drv.Start(ctx, driver.StartRequest{
		Ref: driver.VMRef{DriverID: drv.ID(), Name: name},
	}); err != nil {
		t.Fatalf("Start %q: %v", name, err)
	}

	cmd := executil.CommandHidden(ctx, "wsl.exe", "-d", name, "--exec", "/bin/sh", "-c", "printf '%s|%s' \"$(whoami)\" \"$(cat /etc/alpine-release)\" && echo snap-before > /home/reimsdev/marker.txt")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("exec inside %q failed: %v (output=%q)", name, err, string(out))
	}
	parts := strings.SplitN(strings.TrimSpace(string(out)), "|", 2)
	if len(parts) != 2 || parts[0] != "reimsdev" || !strings.HasPrefix(parts[1], "3.25") {
		t.Fatalf("unexpected whoami|alpine-release output %q", string(out))
	}
	rel := parts[1]
	t.Logf("WSL guest user=%q /etc/alpine-release=%q", parts[0], rel)

	if err := drv.Stop(ctx, name, false, io.Discard, io.Discard); err != nil {
		t.Fatalf("Stop %q: %v", name, err)
	}

	// Real offline VHD snapshot -> mutate -> restore -> verify rollback.
	if err := drv.RunSnapshot(ctx, name, "create", "base-snap", io.Discard, io.Discard); err != nil {
		t.Fatalf("RunSnapshot(create): %v", err)
	}
	if err := executil.CommandHidden(ctx, "wsl.exe", "-d", name, "--exec", "/bin/sh", "-c", "echo mutated > /home/reimsdev/marker.txt").Run(); err != nil {
		t.Fatalf("mutate marker failed: %v", err)
	}
	if err := drv.Stop(ctx, name, false, io.Discard, io.Discard); err != nil {
		t.Fatalf("Stop after mutate: %v", err)
	}
	if err := drv.RunSnapshot(ctx, name, "restore", "base-snap", io.Discard, io.Discard); err != nil {
		t.Fatalf("RunSnapshot(restore): %v", err)
	}
	restoredOut, err := executil.CommandHidden(ctx, "wsl.exe", "-d", name, "--exec", "/bin/cat", "/home/reimsdev/marker.txt").CombinedOutput()
	if err != nil || strings.TrimSpace(string(restoredOut)) != "snap-before" {
		t.Fatalf("snapshot rollback verification failed: out=%q err=%v", string(restoredOut), err)
	}
	if err := drv.Stop(ctx, name, false, io.Discard, io.Discard); err != nil {
		t.Fatalf("Stop before clone: %v", err)
	}

	// Real offline clone via VHD export/import.
	cloned, err := drv.CloneCoWWithInfo(ctx, name, cloneName, io.Discard, io.Discard)
	if err != nil {
		t.Fatalf("CloneCoWWithInfo: %v", err)
	}
	t.Logf("Cloned %q -> %q at %s", name, cloned.Name, cloned.Directory)
	cloneOut, err := executil.CommandHidden(ctx, "wsl.exe", "-d", cloneName, "--exec", "/bin/cat", "/home/reimsdev/marker.txt").CombinedOutput()
	if err != nil || strings.TrimSpace(string(cloneOut)) != "snap-before" {
		t.Fatalf("clone verification failed: out=%q err=%v", string(cloneOut), err)
	}
	if err := drv.Stop(ctx, cloneName, false, io.Discard, io.Discard); err != nil {
		t.Fatalf("Stop clone: %v", err)
	}
	if err := drv.Delete(ctx, cloneName, false, io.Discard, io.Discard); err != nil {
		t.Fatalf("Delete clone: %v", err)
	}
	if err := drv.RunSnapshot(ctx, name, "delete", "base-snap", io.Discard, io.Discard); err != nil {
		t.Fatalf("RunSnapshot(delete): %v", err)
	}
	if err := drv.Delete(ctx, name, false, io.Discard, io.Discard); err != nil {
		t.Fatalf("Delete %q: %v", name, err)
	}
	if _, err := drv.Show(ctx, name); err == nil {
		t.Fatalf("expected %q to be deleted", name)
	}

	afterList, err := drv.List(ctx)
	if err != nil {
		t.Fatalf("List after: %v", err)
	}
	for origName, origState := range beforeNames {
		found := false
		for _, vm := range afterList {
			if vm.Name == origName {
				found = true
				if vm.State != origState {
					t.Errorf("pre-existing distro %q state changed from %q to %q", origName, origState, vm.State)
				}
			}
		}
		if !found {
			t.Errorf("pre-existing distro %q disappeared!", origName)
		}
	}
	t.Logf("REAL WSL E2E PASS: imported, booted, executed Alpine %s, stopped, deleted; %d pre-existing host distro(s) untouched", rel, len(beforeNames))
}
