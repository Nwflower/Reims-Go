package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/dataroot"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/plugin"
	hostsvc "github.com/Nwflower/reims-go/internal/service/host"
)

func cmdDoctor(cfg *config.Config, loc i18n.Locale, root dataroot.Status, args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "Output JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx := context.Background()
	snap := hostsvc.InspectDoctor(ctx, cfg, root, nativeVirtualizationStatus)
	rep := snap.Host
	active := snap.ActiveRuntime
	preflight := collectDoctorPreflight(ctx, cfg, snap)

	if *asJSON {
		return printJSON(doctorJSONPayload(snap, preflight))
	}

	fmt.Printf("=== %s ===\n", i18n.T(loc, "doctor.title"))
	fmt.Printf("%-36s: %s/%s\n", i18n.T(loc, "doctor.os"), rep.OS, rep.Arch)
	fmt.Printf("%-36s: %dC / %dT\n", i18n.T(loc, "doctor.cpu"), rep.PhysicalCores, rep.LogicalCPUs)
	if rep.HasHybridCores {
		writeDoctorHybridCores(os.Stdout, loc, rep)
	}
	if rep.TotalRAMGB > 0 {
		memory := i18n.M(loc, "doctor.ram.total_only", i18n.Vars{"total": rep.TotalRAMGB})
		if rep.MemoryUsageKnown {
			memory = i18n.T(loc, "doctor.ram.detail", rep.TotalRAMGB, rep.AvailRAMGB)
		}
		fmt.Printf("%-36s: %s\n", i18n.T(loc, "doctor.ram"), memory)
	}
	if rep.AppleVirtualization != nil {
		printAppleVirtualizationStatus(loc, rep.AppleVirtualization)
	}
	if rep.FreeDiskGB > 0 {
		fmt.Printf("%-36s: %.1f GB (%s)\n", i18n.T(loc, "doctor.disk"), rep.FreeDiskGB, rep.DataRoot)
	}
	if err := dataroot.Error(loc, root); err != nil {
		fmt.Fprintln(os.Stderr, i18n.FormatCLIError(loc, err))
	}

	if rep.Capabilities.Provider == host.ProviderWHPX {
		whpxKey := "doctor.whpx.unsupported"
		switch rep.WHPX {
		case host.WHPXReady:
			whpxKey = "doctor.whpx.ok"
		case host.WHPXHypervisorOff:
			whpxKey = "doctor.whpx.hypervisor_off"
		case host.WHPXNoHypervisor:
			whpxKey = "doctor.whpx.no_hv"
		case host.WHPXMissing:
			whpxKey = "doctor.whpx.missing"
		}
		fmt.Printf("%-36s: %s\n", i18n.T(loc, "doctor.whpx"), i18n.T(loc, whpxKey))
	}

	if rep.Capabilities.Provider == host.ProviderKVM {
		kvmKey := "doctor.kvm.unsupported"
		switch rep.KVM {
		case host.KVMReady:
			kvmKey = "doctor.kvm.ok"
		case host.KVMMissing:
			kvmKey = "doctor.kvm.missing"
		case host.KVMPermission:
			kvmKey = "doctor.kvm.permission"
		case host.KVMNoVirt:
			kvmKey = "doctor.kvm.no_virt"
		case host.KVMProbing:
			kvmKey = "doctor.kvm.probing"
		}
		fmt.Printf("%-36s: %s\n", i18n.T(loc, "doctor.kvm"), i18n.T(loc, kvmKey))
	}

	printDoctorVulkan(loc, rep)
	needsRuntime := rep.Capabilities.PortableRuntime || rep.Capabilities.WindowsRuntime
	if active == nil && needsRuntime {
		fmt.Printf("%-36s: %s\n", i18n.T(loc, "doctor.runtime"), i18n.T(loc, "doctor.runtime.none"))
	} else if active != nil && needsRuntime {
		fmt.Printf("%-36s: %s\n", i18n.T(loc, "doctor.runtime"), i18n.T(loc, "doctor.runtime.active", active.Commit, active.Dir))
	}
	if needsRuntime || snap.FyRun.Runtime != nil || snap.FyRun.State == host.Failed {
		writeDoctorFyRun(os.Stdout, loc, snap.FyRun)
	}
	if len(rep.DeepBackingChains) > 0 {
		fmt.Printf("%s:\n", i18n.T(loc, "doctor.cow_chain"))
		for _, c := range rep.DeepBackingChains {
			if c.Broken {
				fmt.Printf("  ! %s\n", i18n.T(loc, "doctor.cow_chain.broken", c.VMName, c.Depth, c.Path))
			} else {
				fmt.Printf("  ! %s\n", i18n.T(loc, "doctor.cow_chain.item", c.VMName, c.Depth, host.BackingChainWarnDepth))
			}
		}
	}
	writeDoctorPreflight(os.Stdout, preflight)
	return nil
}

func doctorJSONPayload(snap hostsvc.DoctorSnapshot, preflight plugin.PreflightResult) map[string]any {
	payload := map[string]any{
		"host":      snap.Host,
		"config":    snap.Config,
		"runtime":   snap.ActiveRuntime,
		"fyrun":     snap.FyRun,
		"data_root": snap.DataRoot,
	}
	if len(preflight.Warnings) > 0 || len(preflight.Advices) > 0 {
		payload["preflight"] = preflight
	}
	return payload
}

func writeDoctorFyRun(w io.Writer, loc i18n.Locale, status hostsvc.FyRunStatus) {
	zh := loc == i18n.ZhCN
	runtimeLabel := "FyRun Runtime"
	capLabel := "FyRun x86-macos-q35 (GPU/ROM)"
	if zh {
		runtimeLabel = "FyRun 运行时"
		capLabel = "FyRun x86-macos-q35 (GPU/ROM)"
	}

	var runtimeVal string
	switch status.State {
	case host.Ready:
		if status.Runtime != nil {
			if zh {
				runtimeVal = fmt.Sprintf("就绪 (%s, %s)", status.Runtime.Commit, status.Runtime.Dir)
			} else {
				runtimeVal = fmt.Sprintf("Ready (%s, %s)", status.Runtime.Commit, status.Runtime.Dir)
			}
		} else if zh {
			runtimeVal = "就绪"
		} else {
			runtimeVal = "Ready"
		}
	case host.Failed:
		if status.Runtime != nil {
			if zh {
				runtimeVal = fmt.Sprintf("异常 (%s, %s)", status.Runtime.Commit, status.Runtime.Dir)
			} else {
				runtimeVal = fmt.Sprintf("Failed (%s, %s)", status.Runtime.Commit, status.Runtime.Dir)
			}
		} else if zh {
			runtimeVal = "异常"
		} else {
			runtimeVal = "Failed"
		}
	default:
		if zh {
			runtimeVal = "未安装 (运行 `reims-go runtime install <归档>`)"
		} else {
			runtimeVal = "Not installed (run `reims-go runtime install <archive>`)"
		}
	}

	capVal := "Not ready"
	if status.MacOSQ35 {
		if zh {
			capVal = "就绪 (macOS GPU/ROM 可用)"
		} else {
			capVal = "Ready (macOS GPU/ROM available)"
		}
	} else if status.State == host.Ready {
		if zh {
			capVal = "未就绪 (缺少 macOS GPU/ROM 组件或当前平台不支持)"
		} else {
			capVal = "Not ready (missing macOS GPU/ROM payload or unsupported host)"
		}
	} else if zh {
		capVal = "未就绪"
	}

	fmt.Fprintf(w, "%-36s: %s\n", runtimeLabel, runtimeVal)
	fmt.Fprintf(w, "%-36s: %s\n", capLabel, capVal)
}

func collectDoctorPreflight(ctx context.Context, cfg *config.Config, snap hostsvc.DoctorSnapshot) plugin.PreflightResult {
	if cfg == nil || strings.TrimSpace(cfg.DataRoot) == "" {
		return plugin.PreflightResult{}
	}
	mgr, _, err := openCLIPluginManager(cfg, false)
	if err != nil {
		return plugin.PreflightResult{}
	}
	defer mgr.Close()
	var rtCaps []string
	if snap.ActiveRuntime != nil {
		rtCaps = snap.ActiveRuntime.Manifest.Capabilities
	}
	facts := hostsvc.BuildHostFacts(snap.Host, rtCaps)
	return mgr.Registry().Hooks().DispatchPreflight(ctx, plugin.PreflightPayload{HostFacts: facts})
}

func writeDoctorPreflight(w io.Writer, preflight plugin.PreflightResult) {
	for _, msg := range preflight.Warnings {
		if trimmed := strings.TrimSpace(msg); trimmed != "" {
			fmt.Fprintf(w, "  ! %s\n", trimmed)
		}
	}
	for _, msg := range preflight.Advices {
		if trimmed := strings.TrimSpace(msg); trimmed != "" {
			fmt.Fprintf(w, "  - %s\n", trimmed)
		}
	}
}

func writeDoctorHybridCores(w io.Writer, loc i18n.Locale, rep host.Report) {
	fmt.Fprintf(w, "%-36s: %s\n", i18n.T(loc, "doctor.pcores"), i18n.T(loc, "doctor.pcores.detail", rep.PCoreCount, rep.PCoreMaskHex, rep.PCoreLogicalCPUs))
	if rep.ECoreCount > 0 || rep.LPECoreCount == 0 {
		fmt.Fprintf(w, "%-36s: %s\n", i18n.T(loc, "doctor.ecores"), i18n.T(loc, "doctor.ecores.detail", rep.ECoreCount, rep.ECoreLogicalCPUs))
	}
	if rep.LPECoreCount > 0 {
		fmt.Fprintf(w, "%-36s: %s\n", i18n.T(loc, "doctor.lpecores"), i18n.T(loc, "doctor.lpecores.detail", rep.LPECoreCount, lpeLogicalCPUs(rep)))
	}
}

func lpeLogicalCPUs(rep host.Report) []int {
	var cpus []int
	for _, cpu := range rep.CPUTopology {
		if cpu.Tier == "lpe" {
			cpus = append(cpus, cpu.Index)
		}
	}
	if len(cpus) == 0 && rep.NonLPEMask > 0 && rep.LogicalCPUs > 0 {
		cpus = host.MaskToCPUs(host.AllCPUsMask(rep.LogicalCPUs)&^rep.NonLPEMask, rep.LogicalCPUs)
	}
	return cpus
}

func printDoctorVulkan(loc i18n.Locale, rep host.Report) {
	if !rep.Capabilities.Vulkan {
		return // The native host does not use or probe Vulkan.
	}
	if rep.VulkanProbeError != "" {
		fmt.Printf("%-36s: %s\n", i18n.T(loc, "doctor.gpu"), i18n.M(loc, "doctor.gpu.probe_failed", i18n.Vars{"detail": rep.VulkanProbeError}))
	}
	if len(rep.GPUs) == 0 && rep.VulkanProbeError == "" {
		fmt.Printf("%-36s: %s\n", i18n.T(loc, "doctor.gpu"), i18n.T(loc, "doctor.gpu.none"))
	} else if len(rep.GPUs) > 0 {
		fmt.Printf("%s:\n", i18n.T(loc, "doctor.gpu"))
		for _, g := range rep.GPUs {
			tags := []string{}
			if rep.RecommendedGPU != nil && sameGPU(rep.RecommendedGPU, &g) {
				tags = append(tags, i18n.T(loc, "doctor.gpu.recommended"))
			}
			if g.Compat != "" && (g.Compat != host.GPUCompatSupported || rep.Capabilities.Virtualization != host.Unsupported) {
				tags = append(tags, i18n.T(loc, "doctor.gpu.compat."+string(g.Compat)))
			}
			tagStr := ""
			if len(tags) > 0 {
				tagStr = " [" + strings.Join(tags, " | ") + "]"
			}
			meta := []string{}
			if g.VendorID != "" && g.DeviceID != "" {
				meta = append(meta, g.VendorID+":"+g.DeviceID)
			}
			if g.VulkanVersion != "" {
				meta = append(meta, "Vulkan "+g.VulkanVersion)
			}
			if g.DriverVersion != "" {
				meta = append(meta, "drv "+g.DriverVersion)
			}
			metaStr := ""
			if len(meta) > 0 {
				metaStr = " (" + strings.Join(meta, ", ") + ")"
			}
			fmt.Printf("  - [%s] %s%s%s\n", g.Kind, g.Name, metaStr, tagStr)
			if g.VulkanICD != "" {
				fmt.Printf("      ICD: %s\n", g.VulkanICD)
			}
			if note := formatGPUCompatNote(loc, g); note != "" {
				fmt.Printf("      ! %s\n", note)
			}
		}
	}
}

func sameGPU(a, b *host.GPUInfo) bool {
	if a == nil || b == nil {
		return false
	}
	if a.VendorID != "" && a.DeviceID != "" && b.VendorID != "" && b.DeviceID != "" {
		return a.VendorID == b.VendorID && a.DeviceID == b.DeviceID
	}
	return a.VulkanICD != "" && a.VulkanICD == b.VulkanICD && a.Name == b.Name
}

func formatGPUCompatNote(loc i18n.Locale, g host.GPUInfo) string {
	switch g.CompatCode {
	case "amd_legacy_win_driver":
		return i18n.T(loc, "doctor.gpu.warn.amd_legacy", g.CompatDetail)
	case "amd_rdna2_device_lost":
		return i18n.T(loc, "doctor.gpu.warn.amd_rdna2", g.CompatDetail)
	case "vulkan_too_old":
		return i18n.T(loc, "doctor.gpu.err.vulkan_too_old", g.CompatDetail)
	case "vulkan_missing_extensions":
		return i18n.T(loc, "doctor.gpu.err.missing_ext", g.CompatDetail)
	case "vulkan_cpu":
		return i18n.T(loc, "doctor.gpu.err.vulkan_cpu")
	default:
		return ""
	}
}
