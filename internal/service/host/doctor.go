// Package host provides shared host inspection, optimization aggregation, and
// data-root setup workflows used by both the desktop GUI and the CLI.
package host

import (
	"context"
	"errors"
	"strings"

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
	Runtimes      []rt.Installed  `json:"-"`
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
		rep.SetVirtualization(probeNativeVirt(ctx))
	}
	return withActiveRuntime(rep, cfg, root)
}

// InspectDoctorStartup is InspectDoctor on host.InspectStartup's quick report,
// without the native virtualization probe.
func InspectDoctorStartup(cfg *config.Config, root dataroot.Status) DoctorSnapshot {
	dataRoot := ""
	if cfg != nil {
		dataRoot = cfg.DataRoot
	}
	return withActiveRuntime(host.InspectStartup(dataRoot), cfg, root)
}

func withActiveRuntime(rep host.Report, cfg *config.Config, root dataroot.Status) DoctorSnapshot {
	var active *rt.Installed
	var list []rt.Installed
	// Keep the selected runtime visible for read-only and migrated folders.
	// Portable-runtime hosts depend on its readiness for their default driver.
	var err error
	if cfg != nil {
		list, err = rt.List(cfg)
		if err == nil {
			active, err = activeFromInventory(cfg, list)
		}
	}
	if rep.Capabilities.PortableRuntime || rep.Capabilities.WindowsRuntime {
		switch {
		case active != nil:
			rep.Capabilities.Runner = host.Ready
		case err == nil || errors.Is(err, rt.ErrNoActiveRuntime):
			rep.Capabilities.Runner = host.NotReady
		default:
			rep.Capabilities.Runner = host.Failed
		}
	}
	return DoctorSnapshot{
		Host:          rep,
		Config:        cfg,
		ActiveRuntime: active,
		Runtimes:      list,
		DataRoot:      root,
	}
}

// Resolve ordinary physical installations from the same inventory the UI
// displays. Only runtime owns verification of bundled and stock wire-2 trees.
func activeFromInventory(cfg *config.Config, list []rt.Installed) (*rt.Installed, error) {
	state, _ := rt.LoadMultiKindState(cfg)
	selected := state.ActiveForKind(rt.DefaultKind)
	if selected == "" {
		selected = cfg.ActiveRuntime
	}
	id := strings.TrimPrefix(selected, rt.DefaultKind+"/")
	if strings.HasSuffix(id, "-wire2") || id == "2df30ff" {
		return rt.ResolveActive(cfg)
	}
	var match, only *rt.Installed
	count := 0
	for i := range list {
		r := &list[i]
		kind := r.Kind
		if kind == "" {
			kind = r.Manifest.EffectiveKind()
		}
		if !strings.EqualFold(kind, rt.DefaultKind) {
			continue
		}
		if selected == r.Kind+"/"+r.Commit {
			match = r
			break
		}
		if selected == r.Commit && (match == nil || r.Kind == rt.DefaultKind) {
			match = r
		}
		if r.BundledWith == "" {
			count++
			only = r
		}
	}
	if match == nil && count == 1 {
		match = only
	}
	if match == nil {
		return nil, rt.ErrNoActiveRuntime
	}
	if match.BundledWith != "" {
		return rt.ResolveActive(cfg)
	}
	result := *match
	return &result, nil
}

// EvaluateOptimizations merges core host optimizations with any driver-provided
// OptimizationAdvisor recommendations, keeping the primary core item first.
func EvaluateOptimizations(ctx context.Context, rep host.Report, drivers []driver.Driver) []host.Optimization {
	if rep.Probing {
		return nil // advice on a half-known host would be wrong
	}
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
