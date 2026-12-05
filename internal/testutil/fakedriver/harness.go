package fakedriver

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/plugin"
)

// Harness wires fake driver Sidecars to a real plugin registry, broker, state
// table and driver router, the way the desktop app does.
type Harness struct {
	Registry *plugin.Registry
	Broker   *plugin.Broker
	Router   *driver.Router
	States   *driver.StateTable
	DataRoot string
	StopFile string

	t *testing.T
}

// NewHarness creates an empty harness; the stop file lets a test end every VM
// process of "process" mode at once (it is also created on cleanup).
func NewHarness(t *testing.T) *Harness {
	t.Helper()
	root := t.TempDir()
	reg := plugin.NewRegistry(nil)
	broker := plugin.NewBroker(plugin.NewPluginsLayout(root), reg, nil)
	states := driver.NewStateTable()
	broker.SetVMStateHandler(func(_ string, rep plugin.ReportedVMState) error {
		return states.Report(driver.ReportedStateFromPlugin(rep))
	})
	router := driver.NewRouter(reg, func() string { return root })
	router.SetStateTable(states)
	h := &Harness{Registry: reg, Broker: broker, Router: router, States: states, DataRoot: root,
		StopFile: filepath.Join(t.TempDir(), "stop"), t: t}
	t.Cleanup(func() { _ = os.WriteFile(h.StopFile, nil, 0o644) })
	return h
}

// Add registers one plugin serving one fake driver and returns the driver as
// the host sees it. mode is "hosted" or "process"; the test binary must route
// TestHelperFakeDriver to MaybeServe and TestHelperFakeVM to MaybeRunVM.
func (h *Harness) Add(mode, pluginID, driverID string) driver.Driver {
	h.t.Helper()
	return h.AddWithPermissions(mode, pluginID, driverID)
}

// AddWithPermissions is Add for a plugin that also declares extra permissions
// (for example a `net:` origin).
func (h *Harness) AddWithPermissions(mode, pluginID, driverID string, extra ...string) driver.Driver {
	h.t.Helper()
	exe, err := os.Executable()
	if err != nil {
		h.t.Fatal(err)
	}
	vmRoot := filepath.Join(h.DataRoot, "vms", driverID)
	if err := os.MkdirAll(vmRoot, 0o755); err != nil {
		h.t.Fatal(err)
	}
	layout := plugin.NewPluginsLayout(h.DataRoot)
	sup := plugin.NewSidecarSupervisor(plugin.SidecarOptions{
		PluginID: pluginID, ExePath: exe,
		Args:    []string{"-test.run=^TestHelperFakeDriver$", "--", mode, driverID, vmRoot, "TestHelperFakeVM", h.StopFile},
		DataDir: layout.DataDir(pluginID), Broker: h.Broker, Registry: h.Registry,
	})
	h.t.Cleanup(sup.Stop)
	contrib := plugin.GuestDriverContribution{
		ID: driverID, Name: plugin.LocalizedText{EnUS: driverID}, RuntimeKind: "external",
		Capabilities: Capabilities(mode), PluginID: pluginID,
	}
	if mode == "hosted-console" {
		contrib.ConsoleEndpoint = "driver"
	}
	var drv driver.Driver
	if err := h.Registry.Register(plugin.PluginDef{
		Manifest: plugin.Manifest{
			ID: pluginID, Version: "1.0.0", Name: plugin.LocalizedText{EnUS: pluginID},
			Permissions: append([]string{"driver:vm", "process:spawn", "vm:control"}, extra...),
			Contributes: plugin.Contributes{GuestDrivers: []plugin.GuestDriverContribution{contrib}},
		},
		Source: plugin.SourceBuiltin, Desired: true,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			drv = driver.NewSidecarDriver(contrib, sup)
			h.Registry.RegisterGuestDriver(sc, driverID, drv)
			sc.OnDispose(sup.Stop)
			return nil
		},
	}); err != nil {
		h.t.Fatal(err)
	}
	h.Registry.Reconcile(context.Background())
	if drv == nil {
		h.t.Fatalf("plugin %s did not activate", pluginID)
	}
	return drv
}
