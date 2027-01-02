package macosdriver

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
	"github.com/Nwflower/reims-go/internal/macos/opencore"
	"github.com/Nwflower/reims-go/internal/macos/registry"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/macos/startprep"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

func newFyDriver(t *testing.T) (*ReimsMacOSDriver, string) {
	t.Helper()
	cfg := config.Config{DataRoot: t.TempDir()}
	t.Setenv("REIMS_CTL_CONFIG_DIR", "")
	t.Setenv("REIMS_CTL_DATA_DIR", "")
	d := NewReimsMacOSDriver(func() config.Config { return cfg }, Options{OwnerID: "test.macos"})
	if (d.RuntimeKind() == rt.FyRunKind) != useFyRunMacOS() {
		t.Fatal("unexpected platform runtime")
	}
	d.fyRun = true
	dir := filepath.Join(cfg.DataRoot, "mac")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	doc, err := initialFyConfig(reims.CreateOpts{Name: "mac", CPUs: 4, Memory: "8G", DiskController: "nvme", SSHPort: 2201})
	if err != nil {
		t.Fatal(err)
	}
	doc["future"] = map[string]any{"retain": true}
	if err = d.store().CreateVMConfig(t.Context(), dir, doc); err != nil {
		t.Fatal(err)
	}
	if err = d.store().RegisterVM(t.Context(), "mac", dir); err != nil {
		t.Fatal(err)
	}
	if err = driver.WriteOwnerDriver(dir, d.ID()); err != nil {
		t.Fatal(err)
	}
	return d, dir
}

func TestFyRunRegistryWithoutLegacyRuntime(t *testing.T) {
	d, dir := newFyDriver(t)
	ctx := t.Context()
	if d.ConsoleEndpoint() != "fyrun" || d.RuntimeKind() != rt.FyRunKind {
		t.Fatal("wrong runtime metadata")
	}
	if err := d.Set(ctx, driver.SetRequest{Name: "mac", Changes: map[string]any{"cpus": 6, "memory": "12G", "audio": false, "resolution": "1600x900"}}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := d.InvokeAction(ctx, "mac", "insert", map[string]any{"path": "installer.img"}); err != nil {
		t.Fatal(err)
	}
	info, err := d.Show(ctx, "mac")
	if err != nil || info.CPUs != 6 || info.Memory != "12G" || info.Phase != driver.PhaseInstaller || info.SSHPort != 2201 || info.DriverData["console_endpoint"] != fyrun.ControlEndpoint(dir) {
		t.Fatalf("detail %+v: %v", info, err)
	}
	if _, err := d.InvokeAction(ctx, "mac", "eject", nil); err != nil {
		t.Fatal(err)
	}
	doc, err := registry.ReadVMConfig(dir)
	if err != nil || doc.Table("future")["retain"] != true || doc.Table("q35")["installer"] != nil {
		t.Fatalf("document %v: %v", doc, err)
	}
	list, err := d.List(ctx)
	if err != nil || len(list) != 1 || list[0].State != "stopped" || list[0].Phase != driver.PhaseNormal {
		t.Fatalf("list %+v: %v", list, err)
	}
	if _, err = d.Start(ctx, driver.StartRequest{Ref: driver.NewVMRef(d.ID(), "mac")}); err == nil || !strings.Contains(err.Error(), "FyRun") {
		t.Fatalf("missing runtime: %v", err)
	}
	if err = d.Delete(ctx, "mac", true, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err = registry.ReadVMConfig(dir); err != nil {
		t.Fatal(err)
	}
	if list, err = d.List(ctx); err != nil || len(list) != 0 {
		t.Fatalf("after unregister %+v %v", list, err)
	}
}

func TestFyRunGuardsEveryWriter(t *testing.T) {
	d, dir := newFyDriver(t)
	ctx := t.Context()
	pid := os.Getpid()
	created, _ := host.ProcessCreateTime(uint32(pid))
	raw, _ := json.Marshal(fyrun.RuntimeState{PID: pid, CreatedAt: created, Headless: true})
	state := filepath.Join(dir, "fyrun.state.json")
	if err := os.WriteFile(state, raw, 0600); err != nil {
		t.Fatal(err)
	}
	info, err := d.Show(ctx, "mac")
	if err != nil || info.State != "running" || !info.Headless || info.PID == nil || *info.PID != pid {
		t.Fatalf("live %+v: %v", info, err)
	}
	checks := map[string]func() error{
		"delete":     func() error { return d.Delete(ctx, "mac", false, nil, nil) },
		"unregister": func() error { return d.Delete(ctx, "mac", true, nil, nil) },
		"settings": func() error {
			return d.Set(ctx, driver.SetRequest{Name: "mac", Changes: map[string]any{"cpus": 8}}, nil, nil)
		},
		"clone":    func() error { return d.CloneCoW(ctx, "mac", "other", nil, nil) },
		"resize":   func() error { _, err := d.ResizeDisk(ctx, "mac", "256G", nil, nil); return err },
		"compact":  func() error { _, err := d.CompactDisk(ctx, "mac", nil, nil); return err },
		"snapshot": func() error { return d.RunSnapshot(ctx, "mac", "create", "one", nil, nil) },
		"discard":  func() error { return d.DiscardSuspend(ctx, "mac") },
	}
	for _, op := range []string{"insert", "eject", "upgrade_nvme", "finish_install", "enter_recovery", "update-opencore"} {
		checks[op] = func() error { _, err := d.InvokeAction(ctx, "mac", op, map[string]any{"path": "test.img"}); return err }
	}
	for op, f := range checks {
		if err := f(); !errors.Is(err, startprep.ErrFyRunRunning) {
			t.Errorf("%s: %v", op, err)
		}
	}
	if err := os.Remove(state); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "qemu.pid"), []byte(strconv.Itoa(pid)), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Suspend(ctx, driver.SuspendRequest{Ref: driver.NewVMRef(d.ID(), "mac")}); !errors.Is(err, startprep.ErrLegacyQEMURunning) {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "qemu.pid")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "suspended.part"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := d.DiscardSuspend(ctx, "mac"); !errors.Is(err, startprep.ErrLegacySuspended) {
		t.Fatalf("unexpected discard: %v", err)
	}
}

func TestFyRunIncompleteSuspendRequiresExplicitDiscard(t *testing.T) {
	d, dir := newFyDriver(t)
	if err := os.WriteFile(filepath.Join(dir, "fyrun.vmstate"), []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := d.Delete(t.Context(), "mac", false, nil, nil); err == nil {
		t.Fatal("deleted incomplete snapshot")
	}
	if err := d.DiscardSuspend(t.Context(), "mac"); err != nil {
		t.Fatal(err)
	}
	if err := d.Delete(t.Context(), "mac", false, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestFyRunPickerPreservesVirtualSMC(t *testing.T) {
	assets := prepareMigrateTestAssets(t)
	path := filepath.Join(t.TempDir(), "test.raw")
	asm := opencore.ESPAssembler{}
	if err := asm.Build(opencore.BuildOptions{OpenCoreDir: assets.ocDir, LiluKextPath: assets.liluDir, VirtualSMCKextPath: assets.vsmcDir, ImageSizeMiB: 48}, path); err != nil {
		t.Fatal(err)
	}
	for _, show := range []bool{true, false} {
		if err := setFyPicker(path, show); err != nil {
			t.Fatal(err)
		}
		data, err := opencore.ReadConfigPlist(path)
		if err != nil {
			t.Fatal(err)
		}
		_, rest, ok := bytes.Cut(data, []byte("<key>ShowPicker</key>"))
		if !ok || !bytes.HasPrefix(bytes.TrimSpace(rest), []byte(fmt.Sprintf("<%t/>", show))) {
			t.Fatalf("picker %v", show)
		}
		if status, err := asm.Inspect(path); err != nil || !status.Ready {
			t.Fatalf("lost VirtualSMC %+v %v", status, err)
		}
	}
}
