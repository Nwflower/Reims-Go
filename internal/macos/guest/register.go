package guest

import (
	"strings"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/macos/applevz"
	"github.com/Nwflower/reims-go/internal/macos/goldengate"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/macos/stambhadriver"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
	"github.com/Nwflower/reims-go/internal/version"
)

// VMInventories keep registered VMs discoverable when their driver is unavailable.
func VMInventories() []driver.VMInventory {
	return []driver.VMInventory{
		{DriverID: IDDriver, List: reims.ListRegisteredVMs},
		{DriverID: stambhadriver.StambhaDriverID, List: stambhadriver.Inventory},
		{DriverID: goldengate.DriverID, List: goldengate.Inventory},
		{DriverID: applevz.ID, List: applevz.Inventory},
	}
}

// Register adds the built-in Reims vGPU guest driver, image source, and
// local-vision auto-installer to reg.
func Register(reg *plugin.Registry, cb builtin.HostCallbacks, desiredFn func(string, bool) bool) error {
	if desiredFn == nil {
		desiredFn = func(_ string, def bool) bool { return def }
	}
	ver := strings.TrimPrefix(strings.TrimSpace(version.Version), "v")
	if err := reg.Register(Definition(ver, cb, desiredFn(ID, true))); err != nil {
		return err
	}
	if err := reg.Register(stambhaDefinition(ver, cb, desiredFn)); err != nil {
		return err
	}
	if err := reg.Register(goldengateDefinition(ver, cb, desiredFn)); err != nil {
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
	ver := strings.TrimPrefix(strings.TrimSpace(version.Version), "v")
	if err := reg.Register(appleDefinition(ver, cb.GetConfig, desiredFn == nil || desiredFn(AppleDriverID(), true))); err != nil {
		return err
	}
	return reg.Register(ImagesDefinition(ver, desiredFn == nil || desiredFn(IDImages, true)))
}
