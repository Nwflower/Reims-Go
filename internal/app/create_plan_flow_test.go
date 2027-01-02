package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/linux/wsldriver"
	"github.com/Nwflower/reims-go/internal/macos/macosdriver"
)

func TestAppGetCreatePlanRejectsUnsupportedDriver(t *testing.T) {
	a := &App{cfg: &config.Config{Locale: i18n.EnUS}}
	_, err := a.GetCreatePlan(CreatePlanRequest{DriverID: driver.BuiltinStambhaDriverID})
	var coded *i18n.CodedError
	if !errors.As(err, &coded) || coded.Code != "E_CREATE_PLAN_UNSUPPORTED_DRIVER" {
		t.Fatalf("err = %v, want E_CREATE_PLAN_UNSUPPORTED_DRIVER", err)
	}
}

func lookupPlanDriver(id string) (driver.Driver, bool) {
	d := macosdriver.NewReimsMacOSDriver(nil, macosdriver.Options{LegacyRuntime: true})
	return d, id == d.ID()
}

func TestAppGetCreatePlanReadOnlyAndDeterministic(t *testing.T) {
	dataRoot := filepath.Join(t.TempDir(), "fresh-root")
	a := &App{
		cfg: &config.Config{
			DataRoot: dataRoot,
			Locale:   i18n.ZhCN,
		},
		vm: vmInventoryController{
			lastVMs: []driver.VMListItem{
				{Name: "macos-tahoe", DriverID: driver.BuiltinReimsMacOSDriverID, State: "stopped"},
			},
			lastVMsAt: time.Now(),
		},
	}

	gpu := &host.GPUInfo{Name: "NVIDIA GeForce RTX 4080", Kind: host.GPUDiscrete, VulkanVersion: "1.3"}
	disp := &host.DisplayInfo{Width: 2560, Height: 1440, ScalePct: 125, Primary: true}

	plan, err := a.getCreatePlan(CreatePlanRequest{}, createPlanDeps{
		lookupDriver: lookupPlanDriver,
		inspectHost: func(string) host.Report {
			return host.Report{
				LogicalCPUs:    16,
				TotalRAMGB:     32,
				CommitAvailGB:  24,
				RecommendedGPU: gpu,
				PrimaryDisplay: disp,
			}
		},
		runtimeCaps: func(*config.Config) (bool, bool) { return true, true },
		existingVMNames: func(ctx context.Context, cfg config.Config) []string {
			return a.createPlanExistingVMNames(ctx, cfg)
		},
	})
	if err != nil {
		t.Fatalf("getCreatePlan: %v", err)
	}
	if plan.RecommendedName != "macos-tahoe-2" {
		t.Fatalf("recommended_name = %q, want macos-tahoe-2", plan.RecommendedName)
	}
	if plan.CPUs != 8 || plan.Memory != "12G" || plan.Graphics != "reims-vgpu" || !plan.AutoResolution {
		t.Fatalf("unexpected plan: %+v", plan)
	}
	if plan.NetworkMode != "off" || plan.Network {
		t.Fatalf("offline network = (%q, %v)", plan.NetworkMode, plan.Network)
	}
	if plan.Capture == nil || *plan.Capture {
		t.Fatalf("capture = %v, want pointer to false", plan.Capture)
	}
	if _, err := os.Stat(dataRoot); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("GetCreatePlan must be read-only and not create %s (stat err=%v)", dataRoot, err)
	}

	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatalf("marshal plan: %v", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("unmarshal plan: %v", err)
	}
	for _, wantKey := range []string{
		"source_mode", "macos_version", "recommended_name", "cpus", "memory",
		"disk_size", "disk_controller", "graphics", "gpu", "resolution",
		"auto_resolution", "network_mode", "network", "guest_lang",
		"displays", "borderless", "audio", "logs", "ssh_port", "capture",
	} {
		if _, ok := fields[wantKey]; !ok {
			t.Errorf("JSON missing expected key %q: %s", wantKey, string(raw))
		}
	}
}

func TestAppGetCreatePlanInvalidSourceAndVersion(t *testing.T) {
	a := &App{cfg: &config.Config{Locale: i18n.EnUS}}
	_, err := a.getCreatePlan(CreatePlanRequest{SourceMode: "bad"}, createPlanDeps{lookupDriver: lookupPlanDriver})
	var coded *i18n.CodedError
	if !errors.As(err, &coded) || coded.Code != "E_CREATE_PLAN_INVALID_SOURCE" {
		t.Fatalf("invalid source err = %v, want E_CREATE_PLAN_INVALID_SOURCE", err)
	}

	_, err = a.getCreatePlan(CreatePlanRequest{SourceMode: "apple", MacOSVersion: "not-a-macos"}, createPlanDeps{lookupDriver: lookupPlanDriver})
	coded = nil
	if !errors.As(err, &coded) || coded.Code != "E_CREATE_PLAN_INVALID_VERSION" {
		t.Fatalf("invalid version err = %v, want E_CREATE_PLAN_INVALID_VERSION", err)
	}
}

type noopWSLCommander struct{}

func (noopWSLCommander) Run(_ context.Context, _ ...string) ([]byte, []byte, error) {
	return nil, nil, errors.New("CreatePlan must not invoke wsl.exe")
}

func (noopWSLCommander) StartKeepalive(_ context.Context, _ string) (func(), error) {
	return nil, errors.New("CreatePlan must not start WSL keepalive")
}

type unadvertisedCreatePlanDriver struct {
	driver.Driver
}

func (u unadvertisedCreatePlanDriver) Capabilities() []string {
	// Intentionally omits driver.CapCreatePlan to test D3 capability gating.
	return []string{driver.CapHosted}
}

func (u unadvertisedCreatePlanDriver) CreatePlan(context.Context, driver.CreatePlanInput) (driver.CreatePlanSpec, error) {
	return driver.CreatePlanSpec{RecommendedName: "should-be-blocked"}, nil
}

func TestAppGetCreatePlanSupportsNonMacOSCreatePlanProvider(t *testing.T) {
	dataRoot := filepath.Join(t.TempDir(), "fresh-wsl-root")
	a := &App{cfg: &config.Config{DataRoot: dataRoot, Locale: i18n.EnUS}}
	wslDrv := wsldriver.Options{
		DriverID:  "test.driver.linux-wsl",
		DataRoot:  func() string { return dataRoot },
		Commander: noopWSLCommander{},
	}.NewDriver()

	plan, err := a.getCreatePlan(CreatePlanRequest{
		DriverID: wslDrv.ID(),
		Distro:   "ubuntu",
	}, createPlanDeps{
		inspectHost: func(string) host.Report {
			return host.Report{
				LogicalCPUs: 8,
				TotalRAMGB:  16,
				WSL:         &host.WSLStatus{State: host.Ready, Ready: true},
			}
		},
		existingVMNames: func(context.Context, config.Config) []string {
			return []string{"wsl-ubuntu"}
		},
		lookupDriver: func(id string) (driver.Driver, bool) {
			if id == wslDrv.ID() {
				return wslDrv, true
			}
			return nil, false
		},
	})
	if err != nil {
		t.Fatalf("getCreatePlan(wsl): %v", err)
	}
	if plan.DriverID != wslDrv.ID() {
		t.Fatalf("driver_id = %q, want %q", plan.DriverID, wslDrv.ID())
	}
	if plan.HostReady == nil || !*plan.HostReady {
		t.Fatalf("host_ready = %v, want true", plan.HostReady)
	}
	if plan.RecommendedName != "wsl-ubuntu-2" || plan.CPUs != 4 || plan.Memory != "4G" || plan.SourceMode != "wsl-rootfs" {
		t.Fatalf("unexpected WSL plan: %+v", plan)
	}
	if len(plan.SupportedSourceModes) != 1 || plan.SupportedSourceModes[0] != "wsl-rootfs" {
		t.Fatalf("supported_source_modes = %v", plan.SupportedSourceModes)
	}
	if _, err := os.Stat(dataRoot); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("GetCreatePlan(wsl) must be read-only and not create %s", dataRoot)
	}

	// D3 capability gate: driver implementing CreatePlanProvider WITHOUT declaring CapCreatePlan is rejected.
	_, err = a.getCreatePlan(CreatePlanRequest{DriverID: "test.driver.nocap"}, createPlanDeps{
		lookupDriver: func(string) (driver.Driver, bool) {
			return unadvertisedCreatePlanDriver{Driver: wslDrv}, true
		},
	})
	var coded *i18n.CodedError
	if !errors.As(err, &coded) || coded.Code != "E_CREATE_PLAN_UNSUPPORTED_DRIVER" {
		t.Fatalf("unadvertised CreatePlanProvider err = %v, want E_CREATE_PLAN_UNSUPPORTED_DRIVER", err)
	}

	// Unknown driver still returns E_CREATE_PLAN_UNSUPPORTED_DRIVER.
	_, err = a.getCreatePlan(CreatePlanRequest{DriverID: "unknown.driver"}, createPlanDeps{
		lookupDriver: func(string) (driver.Driver, bool) { return nil, false },
	})
	coded = nil
	if !errors.As(err, &coded) || coded.Code != "E_CREATE_PLAN_UNSUPPORTED_DRIVER" {
		t.Fatalf("unknown driver err = %v, want E_CREATE_PLAN_UNSUPPORTED_DRIVER", err)
	}
}

func TestAppListDistributionsReadOnly(t *testing.T) {
	a := &App{cfg: &config.Config{DataRoot: filepath.Join(t.TempDir(), "unused"), Locale: i18n.EnUS}}
	list := a.ListDistributions()
	if len(list) < 4 {
		t.Fatalf("ListDistributions returned %d entries, want >= 4", len(list))
	}
	seen := map[string]bool{}
	for _, d := range list {
		seen[d.ID] = true
	}
	for _, want := range []string{"debian", "ubuntu", "alpine", "fedora"} {
		if !seen[want] {
			t.Errorf("ListDistributions missing %q", want)
		}
	}
}
