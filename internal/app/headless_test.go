package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
	vmlifecycle "github.com/Nwflower/reims-go/internal/lifecycle"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

type headlessCaptureDriver struct {
	appSecondDriver
	startHeadless  bool
	resumeHeadless bool
	resumes        int
}

func (d *headlessCaptureDriver) Start(ctx context.Context, req driver.StartRequest) (driver.StartResult, error) {
	d.startHeadless = vmstart.Headless(ctx)
	return d.appSecondDriver.Start(ctx, req)
}

func (d *headlessCaptureDriver) Suspend(context.Context, driver.SuspendRequest) (driver.SuspendResult, error) {
	return driver.SuspendResult{}, nil
}

func (d *headlessCaptureDriver) Resume(ctx context.Context, _ driver.ResumeRequest) (driver.StartResult, error) {
	d.resumes++
	d.resumeHeadless = vmstart.Headless(ctx)
	return driver.StartResult{}, nil
}

func (d *headlessCaptureDriver) DiscardSuspend(context.Context, string) error { return nil }

func registerTestDriver(t *testing.T, driverID string, drv driver.Driver) (*plugin.Registry, *driver.Router) {
	t.Helper()
	reg := plugin.NewRegistry(nil)
	if err := reg.Register(plugin.PluginDef{
		Manifest: plugin.Manifest{ID: "test.plugin." + driverID, Version: "1.0.0"},
		Source:   plugin.SourceBuiltin,
		Desired:  true,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			reg.RegisterGuestDriver(sc, driverID, drv)
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	reg.Reconcile(context.Background())
	return reg, driver.NewRouter(reg, nil)
}

func TestHandedStartAndResumePropagateHeadless(t *testing.T) {
	const driverID = "test.driver.headless"
	drv := &headlessCaptureDriver{
		appSecondDriver: appSecondDriver{
			id: driverID,
			vms: []driver.VMInfo{
				{Name: "vm-cold", DriverID: driverID, State: "stopped", Directory: t.TempDir()},
				{Name: "vm-susp", DriverID: driverID, State: "suspended", Directory: t.TempDir()},
			},
		},
	}
	reg, router := registerTestDriver(t, driverID, drv)
	a := &App{
		cfg:          &config.Config{DataRoot: t.TempDir(), Locale: i18n.EnUS},
		lifecycleSvc: vmlifecycle.New(reg, router, nil),
		driverRouter: router,
		vm: vmInventoryController{
			transitions:    map[string]string{},
			pendingChanges: map[string][]PendingChange{},
		},
	}

	if err := a.startVMWithMode(driverID, "vm-cold", true, nil); err != nil {
		t.Fatalf("startVMWithMode headless err = %v", err)
	}
	if drv.starts != 1 || !drv.startHeadless {
		t.Fatalf("starts=%d startHeadless=%t, want 1, true", drv.starts, drv.startHeadless)
	}

	if err := a.resumeVMWithMode(driverID, "vm-susp", true, nil); err != nil {
		t.Fatalf("resumeVMWithMode headless err = %v", err)
	}
	if drv.resumes != 1 || !drv.resumeHeadless {
		t.Fatalf("resumes=%d resumeHeadless=%t, want 1, true", drv.resumes, drv.resumeHeadless)
	}
}

func TestHeadlessRunningVMWindowGuardsAndTargets(t *testing.T) {
	pid := 9876
	drv := &appSecondDriver{
		id: driver.BuiltinReimsMacOSDriverID,
		vms: []driver.VMInfo{{
			Name:      "ci-mac",
			DriverID:  driver.BuiltinReimsMacOSDriverID,
			State:     "running",
			Headless:  true,
			PID:       &pid,
			Directory: t.TempDir(),
		}},
	}
	reg, router := registerTestDriver(t, driver.BuiltinReimsMacOSDriverID, drv)
	a := &App{
		cfg:          &config.Config{DataRoot: t.TempDir(), Locale: i18n.EnUS},
		lifecycleSvc: vmlifecycle.New(reg, router, nil),
		driverRouter: router,
		vm: vmInventoryController{
			transitions:    map[string]string{},
			pendingChanges: map[string][]PendingChange{},
			lastVMs: []driver.VMListItem{{
				Name:     "ci-mac",
				DriverID: driver.BuiltinReimsMacOSDriverID,
				State:    "running",
				Headless: true,
				PID:      &pid,
			}},
			lastVMsAt: time.Now(),
		},
	}

	err := a.FocusVMWindow(driver.BuiltinReimsMacOSDriverID, "ci-mac")
	var coded *i18n.CodedError
	if !errors.As(err, &coded) || coded.Code != "E_VM_HEADLESS" {
		t.Fatalf("FocusVMWindow err = %v, want E_VM_HEADLESS", err)
	}

	_, err = a.ToggleVMFullscreen(driver.BuiltinReimsMacOSDriverID, "ci-mac")
	coded = nil
	if !errors.As(err, &coded) || coded.Code != "E_VM_HEADLESS" {
		t.Fatalf("ToggleVMFullscreen err = %v, want E_VM_HEADLESS", err)
	}

	// Screenshots go through QMP screendump rather than a host window, so
	// CopyVMScreenshot must not reject a headless VM with E_VM_HEADLESS.
	err = a.CopyVMScreenshot(driver.BuiltinReimsMacOSDriverID, "ci-mac")
	coded = nil
	if errors.As(err, &coded) && coded.Code == "E_VM_HEADLESS" {
		t.Fatalf("CopyVMScreenshot should not reject headless VMs with E_VM_HEADLESS: %v", err)
	}

	if targets := imeTargets(a.vm.lastVMs); len(targets) != 0 {
		t.Fatalf("imeTargets should skip headless VMs, got %+v", targets)
	}
	if targets, _ := a.fullscreenHotkeyTargets(a.vm.lastVMs, nil); len(targets) != 0 {
		t.Fatalf("fullscreenHotkeyTargets should skip headless VMs, got %+v", targets)
	}
	if _, ok := a.aspectLockTarget(a.vm.lastVMs[0]); ok {
		t.Fatal("aspectLockTarget should skip headless VMs")
	}

	sigHeadless := a.recordVMList(a.vm.lastVMs).signature
	windowed := append([]driver.VMListItem(nil), a.vm.lastVMs...)
	windowed[0].Headless = false
	sigWindowed := a.recordVMList(windowed).signature
	if sigHeadless == sigWindowed {
		t.Fatalf("recordVMList signature did not change on headless toggle: %q", sigHeadless)
	}
}

var _ driver.SuspendDriver = (*headlessCaptureDriver)(nil)
