// Package host provides shared host inspection, optimization aggregation, and
// data-root setup workflows used by both the desktop GUI and the CLI.
package host

import (
	"context"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/dataroot"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

// DoctorSnapshot is the shared host, active-runtime, and data-root diagnostic
// view returned to both CLI doctor and desktop inspection callers.
type DoctorSnapshot struct {
	Host          host.Report     `json:"host"`
	Config        *config.Config  `json:"config,omitempty"`
	ActiveRuntime *rt.Installed   `json:"runtime,omitempty"`
	DataRoot      dataroot.Status `json:"data_root"`
}

// InspectDoctor collects host hardware/virtualization status (optionally
// enriched by a native virtualization probe) alongside the active runtime.
func InspectDoctor(
	ctx context.Context,
	cfg *config.Config,
	root dataroot.Status,
	probeNativeVirt func(context.Context) *host.AppleVirtualizationStatus,
) DoctorSnapshot {
	dataRoot := ""
	if cfg != nil {
		dataRoot = cfg.DataRoot
	}
	rep := host.Inspect(dataRoot)
	if probeNativeVirt != nil {
		if status := probeNativeVirt(ctx); status != nil {
			rep.AppleVirtualization = status
		}
	}
	var active *rt.Installed
	if cfg != nil {
		active, _ = rt.ResolveActive(cfg)
	}
	return DoctorSnapshot{
		Host:          rep,
		Config:        cfg,
		ActiveRuntime: active,
		DataRoot:      root,
	}
}

// EvaluateOptimizations merges core host optimizations with any driver-provided
// OptimizationAdvisor recommendations, keeping the primary core item first.
func EvaluateOptimizations(ctx context.Context, rep host.Report, drivers []driver.Driver) []host.Optimization {
	core := host.EvaluateCoreOptimizations(rep)
	var extra []host.Optimization
	for _, drv := range drivers {
		if advisor, ok := driver.OptimizationAdvisorOf(drv); ok {
			extra = append(extra, advisor.EvaluateOptimizations(ctx, rep)...)
		}
	}
	if len(core) == 0 {
		return extra
	}
	out := append([]host.Optimization{core[0]}, extra...)
	return append(out, core[1:]...)
}

// BuildHostFacts builds the structured host fact map exposed to plugin hooks
// and declarative rules.
func BuildHostFacts(rep host.Report, rtCaps []string) map[string]any {
	gpuKind := "unknown"
	if rep.RecommendedGPU != nil {
		gpuKind = string(rep.RecommendedGPU.Kind)
	}
	facts := map[string]any{
		"host.os":                rep.OS,
		"host.arch":              rep.Arch,
		"host.whpx":              string(rep.WHPX),
		"host.whpx_irqchip":      rep.WHPXCaps.KernelIrqchipAvailable,
		"host.whpx_nested_virt":  rep.WHPXCaps.NestedVirtProperty,
		"host.needs_cold_reboot": rep.NeedsColdRebootWorkaround,
		"host.gpu_kind":          gpuKind,
		"runtime.capabilities":   rtCaps,
	}
	if rep.MemorySpec != nil && rep.MemorySpec.SpeedMHz > 0 {
		facts["host.memory_speed_mhz"] = rep.MemorySpec.SpeedMHz
		if rep.MemorySpec.MemoryType > 0 {
			facts["host.memory_type"] = rep.MemorySpec.MemoryType
		}
	}
	return facts
}
