package guest

import (
	"github.com/Nwflower/reims-go/internal/macos/arm64driver"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
)

func fyRunArm64Definition(ver string, cb builtin.HostCallbacks, desiredFn func(string, bool) bool) plugin.PluginDef {
	drv := arm64driver.New(cb.GetConfig, cb.ConsoleImages).ManagedByDesktop(cb.StartColdReboot != nil)
	return windowsGuestDriverDef(ver, windowsGuestDriverSpec{
		id:          drv.ID(),
		description: plugin.LocalizedText{ZhCN: "使用原生 FyRun ARM64 JIT 引擎运行 Apple Silicon macOS (vmapple)", EnUS: "Runs ARM64 macOS (vmapple) directly on FyRun's native JIT engine"},
		permissions: []string{"driver:vm", "vm:control"},
		drv:         drv,
		vmRoot:      arm64driver.VMRoot,
		desired:     cb.GetConfig != nil && desiredFn(drv.ID(), true),
	})
}
