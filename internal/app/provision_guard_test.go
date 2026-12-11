package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/control"
	"github.com/Nwflower/reims-go/internal/driver"
	vmlifecycle "github.com/Nwflower/reims-go/internal/lifecycle"
	"github.com/Nwflower/reims-go/internal/macos/installer"
	"github.com/Nwflower/reims-go/internal/plugin"
)

type provisionGuardStubDriver struct {
	stubMultiVMMacOSDriver
	id string
}

func (d *provisionGuardStubDriver) ID() string { return d.id }

func TestPrepareVMProvisionForDriverRejectsReplacedVM(t *testing.T) {
	makeApp := func(t *testing.T, drvID string, vm driver.VMInfo) (*App, *plugin.Manager) {
		t.Helper()
		a, mgr, dataRoot := newHardeningTestApp(t)
		reg := mgr.Registry()
		drv := &provisionGuardStubDriver{
			stubMultiVMMacOSDriver: stubMultiVMMacOSDriver{vms: []driver.VMInfo{vm}},
			id:                     drvID,
		}
		if err := reg.Register(plugin.PluginDef{
			Manifest: plugin.Manifest{Schema: 1, ID: drvID, Version: "1.0.0", Name: plugin.LocalizedText{EnUS: "Stub"}},
			Source:   plugin.SourceBuiltin, Trust: plugin.TrustOfficial, Desired: true,
			Activate: func(_ context.Context, sc *plugin.Scope) error {
				sc.Registry().RegisterGuestDriver(sc, drv.ID(), drv)
				return nil
			},
		}); err != nil {
			t.Fatal(err)
		}
		reg.Reconcile(context.Background())
		a.driverRouter = driver.NewRouter(reg, func() string { return dataRoot })
		a.driverRouter.SetStateTable(a.vmStateTable)
		a.lifecycleSvc = vmlifecycle.New(reg, a.driverRouter, nil)
		return a, mgr
	}

	req := ProvisionRequest{
		FullName:    "Test User",
		AccountName: "testuser",
		Password:    "test-pass-123",
		SLAAccepted: true,
	}

	t.Run("rejects_after_in_process_plugin_delete_and_recreate_at_same_path", func(t *testing.T) {
		vmDir := filepath.Join(t.TempDir(), "mac-vm")
		if err := os.MkdirAll(vmDir, 0o755); err != nil {
			t.Fatal(err)
		}
		vm := driver.VMInfo{DriverID: "test.plugin.driver", Name: "mac-vm", State: "stopped", Directory: vmDir}
		a, mgr := makeApp(t, "test.plugin.driver", vm)

		epoch := a.vmDeleteEpoch(vm.Name)
		guard := newAutoInstallVMGuard(mgr, a.shell.controlGen, a.shell.dataRootGen, epoch, vm)

		// DeleteVM bumps the delete epoch under the per-VM lock, even if the
		// replacement VM later reuses the exact same directory path/inode.
		if err := a.DeleteVM(vm.DriverID, vm.Name, true); err != nil {
			t.Fatalf("DeleteVM failed: %v", err)
		}
		err := a.prepareVMProvisionForDriver(vm.DriverID, vm.Name, guard, req)
		if !errors.Is(err, control.ErrHostNotReady) {
			t.Fatalf("expected ErrHostNotReady after VM deletion, got %v", err)
		}
		if installer.HasProvisionImage(vmDir) {
			t.Fatal("provisioning image must not be staged into replacement VM")
		}
	})

	t.Run("rejects_after_external_dir_delete_and_recreate_at_same_path", func(t *testing.T) {
		vmDir := filepath.Join(t.TempDir(), "mac-ext")
		if err := os.MkdirAll(vmDir, 0o755); err != nil {
			t.Fatal(err)
		}
		vm := driver.VMInfo{DriverID: "test.plugin.driver", Name: "mac-ext", State: "stopped", Directory: vmDir}
		a, mgr := makeApp(t, "test.plugin.driver", vm)

		epoch := a.vmDeleteEpoch(vm.Name)
		guard := newAutoInstallVMGuard(mgr, a.shell.controlGen, a.shell.dataRootGen, epoch, vm)

		// Simulate out-of-process deletion and recreation of the directory at the
		// exact same path string (without bumping in-process deleteEpochs).
		if err := os.RemoveAll(vmDir); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(vmDir, 0o755); err != nil {
			t.Fatal(err)
		}

		err := a.prepareVMProvisionForDriver(vm.DriverID, vm.Name, guard, req)
		if !errors.Is(err, control.ErrHostNotReady) {
			t.Fatalf("expected ErrHostNotReady after external dir replacement, got %v", err)
		}
		if installer.HasProvisionImage(vmDir) {
			t.Fatal("provisioning image must not be staged into externally recreated VM dir")
		}
	})
}
