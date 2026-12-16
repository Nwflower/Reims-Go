package macosdriver

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/host"
)

func findOpt(t *testing.T, opts []host.Optimization, id string) host.Optimization {
	t.Helper()
	for _, o := range opts {
		if o.ID == id {
			return o
		}
	}
	t.Fatalf("optimization %q not found", id)
	return host.Optimization{}
}

func TestEvaluateOptimizationsWin10AndWin11(t *testing.T) {
	win10 := host.Report{WHPX: host.WHPXReady, HasHybridCores: true, PCoreCount: 8, ECoreCount: 4, NeedsColdRebootWorkaround: true,
		WHPXCaps:       host.WHPXCapabilities{APICEmulation: true, KernelIrqchipAvailable: true},
		RecommendedGPU: &host.GPUInfo{Name: "NVIDIA GeForce RTX 4070 Ti", Kind: host.GPUDiscrete, VulkanICD: "nv-vk64.json"}}
	opts := DriverOptimizations(win10, []string{"qemu-whpx-win10-compat.patch"})
	if o := findOpt(t, host.EvaluateCoreOptimizations(win10), "pcore_pin"); o.Status != "recommended" || !o.Supported {
		t.Fatalf("pcore_pin = %+v", o)
	}
	if o := findOpt(t, opts, "kernel_irqchip"); o.Status != "unavailable" || o.Detail != "win10-needs-patch" {
		t.Fatalf("kernel_irqchip = %+v", o)
	}
	if o := findOpt(t, opts, "cold_reboot"); o.Status != "auto" {
		t.Fatalf("cold_reboot = %+v", o)
	}
	opts = DriverOptimizations(win10, []string{"qemu-whpx-win10-compat.patch", "qemu-whpx-win10-startup-ipis.patch"})
	if o := findOpt(t, opts, "kernel_irqchip"); o.Status != "experimental" || !o.Supported {
		t.Fatalf("patched kernel_irqchip = %+v", o)
	}

	win11 := host.Report{WHPX: host.WHPXReady, WHPXCaps: host.WHPXCapabilities{ModernOS: true, APICEmulation: true, KernelIrqchipAvailable: true, NestedVirtProperty: false, NestedVirtProbeError: "0x80370302"}}
	opts = DriverOptimizations(win11, nil)
	if o := findOpt(t, opts, "kernel_irqchip"); o.Status != "unavailable" || o.Detail != "0x80370302" {
		t.Fatalf("win11 broken nested = %+v", o)
	}
	if o := findOpt(t, opts, "cold_reboot"); o.Status != "unavailable" {
		t.Fatalf("win11 cold_reboot = %+v", o)
	}
	opts = DriverOptimizations(win11, []string{"qemu-whpx-nested-virt-nonfatal.patch"})
	if o := findOpt(t, opts, "kernel_irqchip"); o.Status != "recommended" || !o.Supported {
		t.Fatalf("win11 patched = %+v", o)
	}
	win11.WHPXCaps.NestedVirtProperty = true
	win11.WHPXCaps.NestedVirtProbeError = ""
	opts = DriverOptimizations(win11, nil)
	if o := findOpt(t, opts, "kernel_irqchip"); o.Status != "recommended" || !o.Supported {
		t.Fatalf("win11 full support = %+v", o)
	}
}

func TestDriverEvaluateOptimizationsReadsRuntimeCapabilities(t *testing.T) {
	d := newFakeRuntimeDriver(t)
	cfg := d.getConfig()
	manifestPath := filepath.Join(cfg.RuntimesDir(), cfg.ActiveRuntime, "manifest.json")

	win11 := host.Report{
		WHPX: host.WHPXReady,
		WHPXCaps: host.WHPXCapabilities{
			ModernOS:               true,
			APICEmulation:          true,
			KernelIrqchipAvailable: true,
			NestedVirtProperty:     false,
			NestedVirtProbeError:   "0x80370302",
		},
	}

	// Forked runtimes declare capabilities directly with no local patches array.
	if err := os.WriteFile(manifestPath, []byte(`{"schema_version":2,"commit":"c3f4008","kind":"reims-vgpu","runtime_api":"1.0.0","capabilities":["nested-virt-nonfatal","win10-startup-ipis"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	opts := d.EvaluateOptimizations(context.Background(), win11)
	if o := findOpt(t, opts, "kernel_irqchip"); o.Status != "recommended" || !o.Supported || o.Detail != "win11-nested-virt-nonfatal" {
		t.Fatalf("win11 capability manifest kernel_irqchip = %+v", o)
	}

	win10 := host.Report{
		WHPX:                      host.WHPXReady,
		NeedsColdRebootWorkaround: true,
		WHPXCaps:                  host.WHPXCapabilities{APICEmulation: true, KernelIrqchipAvailable: true},
	}
	opts = d.EvaluateOptimizations(context.Background(), win10)
	if o := findOpt(t, opts, "kernel_irqchip"); o.Status != "experimental" || !o.Supported || o.Detail != "win10-startup-ipis" {
		t.Fatalf("win10 capability manifest kernel_irqchip = %+v", o)
	}

	// Explicit empty capabilities must win even if legacy patch metadata is present.
	if err := os.WriteFile(manifestPath, []byte(`{"schema_version":2,"commit":"test","kind":"reims-vgpu","runtime_api":"1.0.0","capabilities":[],"patches":[{"name":"qemu-whpx-nested-virt-nonfatal.patch"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	opts = d.EvaluateOptimizations(context.Background(), win11)
	if o := findOpt(t, opts, "kernel_irqchip"); o.Status != "unavailable" || o.Supported || o.Detail != "0x80370302" {
		t.Fatalf("explicit empty capabilities kernel_irqchip = %+v", o)
	}
}
