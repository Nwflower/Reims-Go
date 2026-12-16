package guest

import (
	"context"
	"runtime"

	"github.com/Nwflower/reims-go/internal/macos/goldengate"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
)

func goldengateDefinition(ver string, cb builtin.HostCallbacks, desiredFn func(string, bool) bool) plugin.PluginDef {
	drv := goldengate.NewDriver(cb.GetConfig, cb.ConsoleImages)
	drv.SetGuestToolsHooks(goldengate.GuestToolsHooks{
		BuildImage: cb.BuildGuestToolsImage,
		ImagePath:  cb.GuestToolsImg,
	})
	pack := plugin.RuntimeKindContribution{
		Kind:          drv.RuntimeKind(),
		Name:          plugin.LocalizedText{ZhCN: "Golden Gate 运行时 (macOS 27)", EnUS: "Golden Gate Runtime (macOS 27)"},
		RequiredFiles: goldengate.RuntimeFiles(),
		DefaultAPIVer: drv.RuntimeAPIRange(),
	}
	return plugin.PluginDef{
		Manifest: plugin.Manifest{
			Schema:         1,
			ID:             goldengate.DriverID,
			Version:        ver,
			Name:           drv.DisplayName(),
			Publisher:      "Reims-Go",
			License:        "Apache-2.0",
			Permissions:    []string{"driver:vm", "vm:control", "runtime:provider", "qmp:write"},
			DefaultEnabled: true,
			Contributes: plugin.Contributes{
				RuntimeKinds: []plugin.RuntimeKindContribution{pack},
				GuestDrivers: []plugin.GuestDriverContribution{{
					ID:              drv.ID(),
					Name:            drv.DisplayName(),
					RuntimeKind:     drv.RuntimeKind(),
					RuntimeAPIRange: drv.RuntimeAPIRange(),
					Capabilities:    drv.Capabilities(),
					CreateSchema:    drv.CreateSchema(),
					SettingsSchema:  drv.SettingsSchema(),
					ConsoleEndpoint: drv.ConsoleEndpoint(),
					PasteCombo:      drv.PasteCombo(),
					VMRoots:         []string{"data/goldengate/vms"},
				}},
			},
		},
		Source:  plugin.SourceBuiltin,
		Trust:   plugin.TrustOfficial,
		Desired: runtime.GOOS == "windows" && runtime.GOARCH == "amd64" && cb.GetConfig != nil && desiredFn(drv.ID(), true),
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			sc.Registry().RegisterRuntimeKind(sc, pack)
			sc.Registry().RegisterGuestDriver(sc, drv.ID(), drv)
			return nil
		},
	}
}
