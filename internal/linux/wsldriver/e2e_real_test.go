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
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanCancel()
		_ = drv.Delete(cleanCtx, name, false, io.Discard, io.Discard)
		drv.Close()
	})

	t0 := time.Now()
	if err := drv.Create(ctx, driver.CreateRequest{
		Name: name,
		Options: map[string]any{
			"rootfs_path": rootfs,
			"distro":      "alpine",
			"wsl_version": 2,
		},
	}, io.Discard, io.Discard); err != nil {
		t.Fatalf("Create WSL distro %q: %v", name, err)
	}
	t.Logf("Imported %q via wsldriver in %s", name, time.Since(t0).Round(time.Millisecond))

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

	cmd := executil.CommandHidden(ctx, "wsl.exe", "-d", name, "--", "cat", "/etc/alpine-release")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("exec inside %q failed: %v (output=%q)", name, err, string(out))
	}
	rel := strings.TrimSpace(string(out))
	t.Logf("WSL guest /etc/alpine-release = %q", rel)
	if !strings.HasPrefix(rel, "3.25") {
		t.Fatalf("unexpected /etc/alpine-release %q", rel)
	}

	if err := drv.Stop(ctx, name, false, io.Discard, io.Discard); err != nil {
		t.Fatalf("Stop %q: %v", name, err)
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
