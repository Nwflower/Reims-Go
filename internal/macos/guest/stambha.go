package guest

import (
	"github.com/Nwflower/reims-go/internal/macos/stambhadriver"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
)

// Keep the bridge optional: disabling Npcap must not block NAT guests or IPSW restoration.
func stambhaDefinition(ver string, cb builtin.HostCallbacks, desiredFn func(string, bool) bool) plugin.PluginDef {
	drv := stambhadriver.NewStambhaDriver(cb.GetConfig, cb.ConsoleImages)
	pack := plugin.RuntimeKindContribution{
		Kind:          drv.RuntimeKind(),
		Name:          plugin.LocalizedText{ZhCN: "Stambha 运行时", EnUS: "Stambha Runtime"},
		RequiredFiles: stambhadriver.StambhaRuntimeFiles(),
		DefaultAPIVer: drv.RuntimeAPIRange(),
	}
	return windowsGuestDriverDef(ver, windowsGuestDriverSpec{
		id:           stambhadriver.StambhaDriverID,
		permissions:  []string{"driver:vm", "vm:control", "runtime:provider"},
		runtimeKinds: []plugin.RuntimeKindContribution{pack},
		drv:          drv,
		vmRoot:       "data/stambha/vms",
		desired:      cb.GetConfig != nil && desiredFn(drv.ID(), true),
		activate: func(sc *plugin.Scope) {
			drv.BridgeEnabled = func() bool { return sc.Registry().IsActive(builtin.IDNpcapBridge) }
			sc.Registry().RegisterRuntimeKind(sc, pack)
		},
	})
}
