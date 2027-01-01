package guest

import (
	"context"
	"runtime"

	"github.com/Nwflower/reims-go/internal/macos/arm64driver"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
)

func fyRunArm64Definition(ver string, cb builtin.HostCallbacks, desiredFn func(string, bool) bool) plugin.PluginDef {
	drv := arm64driver.New(cb.GetConfig, cb.ConsoleImages)
	return plugin.PluginDef{
		Manifest: plugin.Manifest{
			Schema:         1,
			ID:             drv.ID(),
			Version:        ver,
			Name:           drv.DisplayName(),
			Description:    plugin.LocalizedText{ZhCN: "使用原生 FyRun ARM64 JIT 引擎运行 Apple Silicon macOS (vmapple)", EnUS: "Runs ARM64 macOS (vmapple) directly on FyRun's native JIT engine"},
			Publisher:      "Reims-Go",
			License:        "Apache-2.0",
			Permissions:    []string{"driver:vm", "vm:control"},
			DefaultEnabled: true,
			Contributes: plugin.Contributes{
				GuestDrivers: []plugin.GuestDriverContribution{{
					ID:              drv.ID(),
					Name:            drv.DisplayName(),
					RuntimeKind:     drv.RuntimeKind(),
					RuntimeAPIRange: drv.RuntimeAPIRange(),
					Capabilities:    drv.Capabilities(),
					CreateSchema:    drv.CreateSchema(),
					SettingsSchema:  drv.SettingsSchema(),
					VMRoots:         []string{arm64driver.VMRoot},
				}},
			},
		},
		Source:  plugin.SourceBuiltin,
		Trust:   plugin.TrustOfficial,
		Desired: runtime.GOOS == "windows" && runtime.GOARCH == "amd64" && cb.GetConfig != nil && desiredFn(drv.ID(), true),
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			sc.Registry().RegisterGuestDriver(sc, drv.ID(), drv)
			return nil
		},
	}
}
