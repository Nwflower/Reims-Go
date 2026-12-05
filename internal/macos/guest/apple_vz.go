package guest

import (
	"context"
	"path/filepath"
	"runtime"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/macos/applevz"
	"github.com/Nwflower/reims-go/internal/plugin"
)

// UsesAppleVirtualization identifies hosts for the native Apple Silicon driver.
func UsesAppleVirtualization() bool { return runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" }

// AppleDriverID identifies the native driver in CLI creation requests.
func AppleDriverID() string { return applevz.ID }

// AppleVMRoot is the directory used by the native driver's VM inventory.
func AppleVMRoot(dataRoot string) string { return filepath.Join(dataRoot, applevz.VMRoot) }

// ProbeAppleVirtualization checks the installed native helper without opening a VM.
func ProbeAppleVirtualization(ctx context.Context) error {
	return applevz.New(applevz.Options{}).Probe(ctx)
}

func appleDefinition(ver string, getConfig func() config.Config, desired bool) plugin.PluginDef {
	drv := applevz.New(applevz.Options{DataRoot: func() string {
		if getConfig == nil {
			return ""
		}
		return getConfig().DataRoot
	}})
	return plugin.PluginDef{
		Manifest: plugin.Manifest{
			Schema: 1, ID: applevz.ID, Version: ver, Name: drv.DisplayName(),
			Description: plugin.LocalizedText{
				ZhCN: "在 Apple 芯片 Mac 上运行 ARM64 macOS 虚拟机",
				EnUS: "Runs ARM64 macOS VMs on Apple silicon",
			},
			Publisher: "Reims-Go", License: "Apache-2.0", DefaultEnabled: true,
			Permissions: []string{"driver:vm", "vm:control"},
			Contributes: plugin.Contributes{GuestDrivers: []plugin.GuestDriverContribution{{
				ID: drv.ID(), Name: drv.DisplayName(), RuntimeKind: drv.RuntimeKind(),
				Capabilities: drv.Capabilities(), VMRoots: []string{applevz.VMRoot},
			}}},
		},
		Source: plugin.SourceBuiltin, Trust: plugin.TrustOfficial, Desired: desired,
		Activate: func(_ context.Context, scope *plugin.Scope) error {
			scope.Registry().RegisterGuestDriver(scope, drv.ID(), drv)
			return nil
		},
	}
}
