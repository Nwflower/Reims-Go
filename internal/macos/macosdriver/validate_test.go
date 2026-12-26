package macosdriver

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
)

func TestReimsMacOSDriverValidateCreateRejectsLeftoverDir(t *testing.T) {
	cfg := config.Config{DataRoot: t.TempDir()}
	leftover := filepath.Join(cfg.XDGDataDir(), "reims-ctl", "vms", "macos-tahoe2")
	if err := os.MkdirAll(leftover, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(leftover, "vm.toml"), []byte("name = \"macos-tahoe2\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d := NewReimsMacOSDriver(func() config.Config { return cfg })
	issues := d.ValidateCreate(context.Background(), driver.CreateRequest{
		Name: "macos-tahoe2",
		Options: map[string]any{
			"cpus":      2,
			"memory":    "4G",
			"disk_size": "64G",
		},
	})
	found := false
	for _, is := range issues {
		if is.Field == "dir" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected dir validation issue for leftover VM folder, got %+v", issues)
	}
}

// A running `reims-ctl create` is unregistered and has no vm.toml until it ends,
// so its directory looks the same as one left by a killed create.
func TestReimsMacOSDriverKeepsDirOfRunningCreate(t *testing.T) {
	d := newFakeRuntimeDriver(t)
	ctx := context.Background()
	cfg := d.getConfig()
	target := filepath.Join(cfg.XDGDataDir(), "reims-ctl", "vms", "new-mac")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	disk := filepath.Join(target, "disk.qcow2")
	for _, path := range []string{filepath.Join(target, ".reims-ctl-creating"), disk} {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	var out bytes.Buffer
	if err := d.Create(ctx, driver.CreateRequest{Name: "new-mac"}, &out, &out); err == nil {
		t.Fatal("Create succeeded in a directory another create is using")
	}
	if _, err := os.Stat(disk); err != nil {
		t.Fatalf("Create removed the directory of a running create: %v", err)
	}

	source, err := d.Show(ctx, "recovery-vm")
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"vm.toml": "disk = \"disk.qcow2\"\n", "disk.qcow2": ""} {
		if err := os.WriteFile(filepath.Join(source.Directory, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Non-empty target directory with a running-create marker is rejected up front
	// before overlay creation, preserving the existing files untouched.
	err = d.CloneCoW(ctx, "recovery-vm", "new-mac", &out, &out)
	if err == nil {
		t.Fatalf("CloneCoW succeeded in a directory another create is using; output: %s", out.String())
	}
	if strings.Contains(out.String(), "Creating CoW overlay") {
		t.Fatalf("CloneCoW reached overlay creation despite non-empty target directory; output: %s", out.String())
	}
	if _, err := os.Stat(disk); err != nil {
		t.Fatalf("CloneCoW removed the directory of a running create: %v", err)
	}
}

func TestReimsMacOSDriverCreateProtectsRegisteredVMInAbortedDir(t *testing.T) {
	d := newFakeRuntimeDriver(t)
	vms, err := d.List(context.Background())
	if err != nil || len(vms) == 0 {
		t.Fatalf("List = %+v, %v", vms, err)
	}
	parent := filepath.Dir(vms[0].Directory)
	marker := filepath.Join(parent, ".reims-ctl-creating")
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	err = d.Create(context.Background(), driver.CreateRequest{
		Name: "new-mac",
		Dir:  parent,
	}, &stdout, &stderr)
	if err == nil {
		t.Fatal("expected Create to reject aborted dir holding registered VMs")
	}
	if _, statErr := os.Stat(vms[0].Directory); statErr != nil {
		t.Fatalf("registered VM dir %s must not be removed: %v", vms[0].Directory, statErr)
	}
}

func TestRuntimeWithoutNativeAIOSkipsDefaultAndPreservesSavedCache(t *testing.T) {
	d, dir, commands := newColdDisplayDriver(t, "1920x1080", "reims-vgpu")
	path := filepath.Join(dir, "vm.toml")
	const saved = "disk = 'system.qcow2'\n[q35]\ndisk_cache = 'none'\n"
	if err := os.WriteFile(path, []byte(saved), 0600); err != nil {
		t.Fatal(err)
	}
	for _, changes := range []map[string]any{
		{"disk_cache": "default"},
		{"disk_cache": " DEFAULT ", "resolution": "1600x900"},
		{"resolution": "1920x1080"},
	} {
		var log bytes.Buffer
		if err := d.Set(t.Context(), driver.SetRequest{Name: "normal-vm", Changes: changes}, &log, &log); err != nil {
			t.Fatalf("set %v: %v (%s)", changes, err, log.String())
		}
	}
	if got := commands(); got != "set normal-vm --resolution 1600x900\nset normal-vm --resolution 1920x1080\n" {
		t.Fatalf("unexpected settings commands: %q", got)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != saved {
		t.Fatalf("saved cache changed: %q, %v", got, err)
	}
}

func TestRuntimeWithoutNativeAIOBlocksPhysicalVMBeforeStartPreparation(t *testing.T) {
	d, dir, commands := newColdDisplayDriver(t, "1920x1080", "reims-vgpu")
	if err := os.WriteFile(filepath.Join(dir, "vm.toml"), []byte(`disk = '\\.\PhysicalDrive3'`), 0600); err != nil {
		t.Fatal(err)
	}
	req := driver.StartRequest{Ref: driver.NewVMRef(d.ID(), "normal-vm")}
	_, err := d.startWithHost(t.Context(), req, coldDisplayHost)
	if err == nil || err.Error() != i18n.T(d.getConfig().Locale, "validate.raw_disk_requires_runtime") || commands() != "" {
		t.Fatalf("start error = %v, commands = %q", err, commands())
	}
}

func TestReimsMacOSDriverRejectsDiskCacheAndRawDiskWithoutCapability(t *testing.T) {
	d := newFakeRuntimeDriver(t)
	ctx := context.Background()
	var out bytes.Buffer

	if err := d.Create(ctx, driver.CreateRequest{
		Name:    "new-mac",
		Options: map[string]any{"disk_cache": "unsafe"},
	}, &out, &out); err == nil || !strings.Contains(err.Error(), "--disk-cache") {
		t.Fatalf("expected runtime capability error for Create disk_cache, got %v", err)
	}

	if err := d.Create(ctx, driver.CreateRequest{
		Name:    "new-mac",
		Options: map[string]any{"disk": `\\.\Harddisk1Partition2`, "disk_mode": "in-place"},
	}, &out, &out); err == nil {
		t.Fatalf("expected runtime capability error for Create raw disk")
	}

	if err := d.Set(ctx, driver.SetRequest{
		Name:    "normal-vm",
		Changes: map[string]any{"disk_cache": "none"},
	}, &out, &out); err == nil || !strings.Contains(err.Error(), "--disk-cache") {
		t.Fatalf("expected runtime capability error for Set disk_cache, got %v", err)
	}
}
