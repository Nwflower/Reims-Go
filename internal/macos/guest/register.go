package guest

import (
	"context"
	"runtime"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/macos/applevz"
	"github.com/Nwflower/reims-go/internal/macos/arm64driver"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/macos/stambhadriver"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
)

type builtinGuestDriver interface {
	ID() string
	DisplayName() plugin.LocalizedText
	RuntimeKind() string
	RuntimeAPIRange() string
	Capabilities() []string
	CreateSchema() *plugin.SettingsSchema
	SettingsSchema() *plugin.SettingsSchema
}

type windowsGuestDriverSpec struct {
	id           string
	description  plugin.LocalizedText
	permissions  []string
	runtimeKinds []plugin.RuntimeKindContribution
	drv          builtinGuestDriver
	vmRoot       string
	desired      bool
	activate     func(*plugin.Scope)
}

func windowsGuestDriverDef(ver string, spec windowsGuestDriverSpec) plugin.PluginDef {
	guest := plugin.GuestDriverContribution{
		ID:              spec.drv.ID(),
		Name:            spec.drv.DisplayName(),
		RuntimeKind:     spec.drv.RuntimeKind(),
		RuntimeAPIRange: spec.drv.RuntimeAPIRange(),
		Capabilities:    spec.drv.Capabilities(),
		CreateSchema:    spec.drv.CreateSchema(),
		SettingsSchema:  spec.drv.SettingsSchema(),
		VMRoots:         []string{spec.vmRoot},
	}
	return plugin.PluginDef{
		Manifest: plugin.Manifest{
			Schema:         1,
			ID:             spec.id,
			Version:        ver,
			Name:           spec.drv.DisplayName(),
			Description:    spec.description,
			Publisher:      "Reims-Go",
			License:        "Apache-2.0",
			Permissions:    spec.permissions,
			DefaultEnabled: true,
			Contributes: plugin.Contributes{
				RuntimeKinds: spec.runtimeKinds,
				GuestDrivers: []plugin.GuestDriverContribution{guest},
			},
		},
		Source:  plugin.SourceBuiltin,
		Trust:   plugin.TrustOfficial,
		Desired: runtime.GOOS == "windows" && runtime.GOARCH == "amd64" && spec.desired,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			if spec.activate != nil {
				spec.activate(sc)
			}
			sc.Registry().RegisterGuestDriver(sc, guest.ID, spec.drv)
			return nil
		},
	}
}

// VMInventories keep registered VMs discoverable when their driver is unavailable.
func VMInventories() []driver.VMInventory {
	return []driver.VMInventory{
		{DriverID: IDDriver, List: reims.ListRegisteredVMs},
		{DriverID: arm64driver.DriverID, List: arm64driver.Inventory},
		{DriverID: stambhadriver.StambhaDriverID, List: stambhadriver.Inventory},
		{DriverID: applevz.ID, List: applevz.Inventory},
	}
}

// Register adds the built-in Reims vGPU guest driver, image source, and
// local-vision auto-installer to reg.
func Register(reg *plugin.Registry, cb builtin.HostCallbacks, desiredFn func(string, bool) bool) error {
	if desiredFn == nil {
		desiredFn = func(_ string, def bool) bool { return def }
	}
	ver := builtin.AppVersion()
	if err := reg.Register(Definition(ver, cb, desiredFn(ID, true))); err != nil {
		return err
	}
	if err := reg.Register(fyRunArm64Definition(ver, cb, desiredFn)); err != nil {
		return err
	}
	if err := reg.Register(stambhaDefinition(ver, cb, desiredFn)); err != nil {
		return err
	}
	if err := reg.Register(ImagesDefinition(ver, desiredFn(IDImages, true))); err != nil {
		return err
	}
	return reg.Register(AutoInstallDefinition(ver, cb, desiredFn(IDAutoInstall, true)))
}

// RegisterForHost selects the local backend without losing the other backend's
// registered VMs: the router's read-only inventories still expose those entries.
func RegisterForHost(reg *plugin.Registry, cb builtin.HostCallbacks, desiredFn func(string, bool) bool) error {
	if !UsesAppleVirtualization() {
		return Register(reg, cb, desiredFn)
	}
	ver := builtin.AppVersion()
	if err := reg.Register(appleDefinition(ver, cb.GetConfig, desiredFn == nil || desiredFn(AppleDriverID(), true))); err != nil {
		return err
	}
	return reg.Register(ImagesDefinition(ver, desiredFn == nil || desiredFn(IDImages, true)))
}
