package guest

import (
	"strings"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
	"github.com/Nwflower/reims-go/internal/version"
)

// VMInventory keeps registered VMs discoverable while macOS support is disabled.
func VMInventory() driver.VMInventory {
	return driver.VMInventory{DriverID: IDDriver, List: reims.ListRegisteredVMs}
}

// Register adds the optional built-in macOS plugins (guest driver, image source,
// and local-vision auto-installer) to reg.
func Register(reg *plugin.Registry, cb builtin.HostCallbacks, desiredFn func(string, bool) bool) error {
	if desiredFn == nil {
		desiredFn = func(_ string, def bool) bool { return def }
	}
	ver := strings.TrimPrefix(strings.TrimSpace(version.Version), "v")
	if err := reg.Register(Definition(ver, cb, desiredFn(ID, true))); err != nil {
		return err
	}
	if err := reg.Register(ImagesDefinition(ver, desiredFn(IDImages, true))); err != nil {
		return err
	}
	return reg.Register(AutoInstallDefinition(ver, cb, desiredFn(IDAutoInstall, true)))
}
