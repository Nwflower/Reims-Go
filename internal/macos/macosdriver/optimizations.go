package macosdriver

import (
	"context"
	"strings"

	"github.com/Nwflower/reims-go/internal/host"
)

// DriverOptimizations returns only macOS/WHPX recommendations. The host adds
// its driver-independent facts once; startup uses the same runtime capabilities.
func DriverOptimizations(rep host.Report, runtimeCapabilities []string) []host.Optimization {
	hasCapability := func(substr string) bool {
		for _, c := range runtimeCapabilities {
			if strings.Contains(strings.ToLower(c), strings.ToLower(substr)) {
				return true
			}
		}
		return false
	}
	var out []host.Optimization
	switch {
	case rep.WHPX != host.WHPXReady || !rep.WHPXCaps.KernelIrqchipAvailable:
		out = append(out, host.Optimization{ID: "kernel_irqchip", Status: "unavailable", Supported: false})
	case !rep.NeedsColdRebootWorkaround:
		if rep.WHPXCaps.NestedVirtProperty || hasCapability("nested-virt-nonfatal") {
			detail := ""
			if !rep.WHPXCaps.NestedVirtProperty {
				detail = "win11-nested-virt-nonfatal"
			}
			out = append(out, host.Optimization{ID: "kernel_irqchip", Status: "recommended", Supported: true, Recommended: true, Detail: detail})
		} else {
			out = append(out, host.Optimization{ID: "kernel_irqchip", Status: "unavailable", Supported: false, Detail: rep.WHPXCaps.NestedVirtProbeError})
		}
	default:
		if hasCapability("startup-ipis") {
			out = append(out, host.Optimization{ID: "kernel_irqchip", Status: "experimental", Supported: true, Detail: "win10-startup-ipis"})
		} else {
			out = append(out, host.Optimization{ID: "kernel_irqchip", Status: "unavailable", Supported: false, Detail: "win10-needs-patch"})
		}
	}
	if rep.NeedsColdRebootWorkaround {
		out = append(out, host.Optimization{ID: "cold_reboot", Status: "auto", Supported: true, Recommended: true})
	} else {
		out = append(out, host.Optimization{ID: "cold_reboot", Status: "unavailable", Supported: false})
	}
	return out
}

func (d *ReimsMacOSDriver) EvaluateOptimizations(_ context.Context, rep host.Report) []host.Optimization {
	if d.fyRun {
		if _, err := d.fyRuntime(); err != nil {
			return nil
		}
		return []host.Optimization{{ID: "cold_reboot", Status: "auto", Supported: true, Recommended: true}}
	}
	var capabilities []string
	if _, active, err := d.startClient(); err == nil {
		capabilities = active.Manifest.EffectiveCapabilities()
	}
	return DriverOptimizations(rep, capabilities)
}
