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
	hostsvc "github.com/Nwflower/reims-go/internal/service/host"
)

func cmdDoctor(cfg *config.Config, loc i18n.Locale, root dataroot.Status, args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "Output JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	snap := hostsvc.InspectDoctor(context.Background(), cfg, root, func(ctx context.Context) *host.AppleVirtualizationStatus {
		native, err := nativeVirtualizationStatus(ctx)
		if !native {
			return nil
		}
		st := &host.AppleVirtualizationStatus{Ready: err == nil}
		if err != nil {
			st.Detail = i18n.FormatCLIError(loc, err)
		}
		return st
	})
	rep := snap.Host
	active := snap.ActiveRuntime

	if *asJSON {
		payload := map[string]any{
			"host":      rep,
			"config":    cfg,
			"runtime":   active,
			"data_root": root,
		}
		return printJSON(payload)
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

	if rep.AppleVirtualization == nil {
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

	printDoctorVulkan(loc, rep)
	if active == nil {
		fmt.Printf("%-36s: %s\n", i18n.T(loc, "doctor.runtime"), i18n.T(loc, "doctor.runtime.none"))
	} else {
		fmt.Printf("%-36s: %s\n", i18n.T(loc, "doctor.runtime"), i18n.T(loc, "doctor.runtime.active", active.Commit, active.Dir))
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
	return nil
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
	if rep.AppleVirtualization != nil && rep.VulkanProbeError == "" && len(rep.GPUs) == 0 {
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
			if g.Compat != "" {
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
