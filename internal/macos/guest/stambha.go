package guest

import (
	"context"
	"runtime"

	"github.com/Nwflower/reims-go/internal/macos/stambhadriver"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
)

// Keep the bridge optional: disabling Npcap must not block NAT guests or IPSW restoration.
func stambhaDefinition(ver string, cb builtin.HostCallbacks, desiredFn func(string, bool) bool) plugin.PluginDef {
	drv := stambhadriver.NewStambhaDriver(cb.GetConfig, cb.ConsoleImages)
	pack := plugin.RuntimeKindContribution{
		Kind: drv.RuntimeKind(), Name: plugin.LocalizedText{ZhCN: "Stambha 运行时", EnUS: "Stambha Runtime"},
		RequiredFiles: stambhadriver.StambhaRuntimeFiles(),
		DefaultAPIVer: drv.RuntimeAPIRange(),
	}
	return plugin.PluginDef{
		Manifest: plugin.Manifest{Schema: 1, ID: stambhadriver.StambhaDriverID, Version: ver,
			Name: drv.DisplayName(), Publisher: "Reims-Go", License: "Apache-2.0",
			Permissions: []string{"driver:vm", "vm:control", "runtime:provider"}, DefaultEnabled: true,
			Contributes: plugin.Contributes{RuntimeKinds: []plugin.RuntimeKindContribution{pack},
				GuestDrivers: []plugin.GuestDriverContribution{{ID: drv.ID(), Name: drv.DisplayName(), RuntimeKind: drv.RuntimeKind(),
					RuntimeAPIRange: drv.RuntimeAPIRange(), Capabilities: drv.Capabilities(),
					CreateSchema: drv.CreateSchema(), SettingsSchema: drv.SettingsSchema(),
					VMRoots: []string{"data/stambha/vms"}}}},
		},
		Source: plugin.SourceBuiltin, Trust: plugin.TrustOfficial,
		Desired: runtime.GOOS == "windows" && runtime.GOARCH == "amd64" && cb.GetConfig != nil && desiredFn(drv.ID(), true),
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			drv.BridgeEnabled = func() bool { return sc.Registry().IsActive(builtin.IDNpcapBridge) }
			sc.Registry().RegisterRuntimeKind(sc, pack)
			sc.Registry().RegisterGuestDriver(sc, drv.ID(), drv)
			return nil
		},
	}
}
