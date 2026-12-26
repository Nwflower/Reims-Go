package cli

import (
	"bytes"
	"context"
	"runtime"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/plugin"
	hostsvc "github.com/Nwflower/reims-go/internal/service/host"
)

func TestWriteDoctorHybridCoresThreeTier(t *testing.T) {
	var topo []host.LogicalCPUInfo
	for lp := 0; lp < 16; lp++ {
		tier := "e"
		switch {
		case lp < 4:
			tier = "p"
		case lp >= 12:
			tier = "lpe"
		}
		topo = append(topo, host.LogicalCPUInfo{Index: lp, CoreIndex: lp, Tier: tier})
	}
	rep := host.Report{
		LogicalCPUs:       16,
		PhysicalCores:     16,
		HasHybridCores:    true,
		PCoreCount:        4,
		ECoreCount:        8,
		LPECoreCount:      4,
		PCoreMask:         0x000F,
		PCoreMaskHex:      "0xF",
		PCoreLogicalCPUs:  []int{0, 1, 2, 3},
		ECoreLogicalCPUs:  []int{4, 5, 6, 7, 8, 9, 10, 11},
		NonLPEMask:        0x0FFF,
		NonLPEMaskHex:     "0xFFF",
		NonLPELogicalCPUs: []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11},
		CPUTopology:       topo,
	}

	var zh bytes.Buffer
	writeDoctorHybridCores(&zh, i18n.ZhCN, rep)
	zhOut := zh.String()
	for _, want := range []string{
		"P-Core 性能核", "4 核，掩码 0xF（CPU [0 1 2 3]）",
		"E-Core 能效核", "8 核（CPU [4 5 6 7 8 9 10 11]）",
		"LP-E 低功耗核", "4 核（CPU [12 13 14 15]）",
	} {
		if !strings.Contains(zhOut, want) {
			t.Errorf("zh output missing %q:\n%s", want, zhOut)
		}
	}

	var en bytes.Buffer
	writeDoctorHybridCores(&en, i18n.EnUS, rep)
	enOut := en.String()
	for _, want := range []string{
		"P-Cores (Performance)", "4 cores, mask 0xF (CPUs [0 1 2 3])",
		"E-Cores (Efficiency)", "8 cores (CPUs [4 5 6 7 8 9 10 11])",
		"LP-E Cores (Low-Power)", "4 cores (CPUs [12 13 14 15])",
	} {
		if !strings.Contains(enOut, want) {
			t.Errorf("en output missing %q:\n%s", want, enOut)
		}
	}
}

func TestWriteDoctorHybridCoresTwoTierOmitsLPE(t *testing.T) {
	rep := host.Report{
		LogicalCPUs:      20,
		PhysicalCores:    14,
		HasHybridCores:   true,
		PCoreCount:       6,
		ECoreCount:       8,
		PCoreMask:        0x0FFF,
		PCoreMaskHex:     "0xFFF",
		PCoreLogicalCPUs: []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11},
		ECoreLogicalCPUs: []int{12, 13, 14, 15, 16, 17, 18, 19},
	}

	var out bytes.Buffer
	writeDoctorHybridCores(&out, i18n.EnUS, rep)
	got := out.String()
	if strings.Contains(got, "LP-E") {
		t.Fatalf("unexpected LP-E line for two-tier CPU:\n%s", got)
	}
}

func TestLPELogicalCPUsFallsBackToNonLPEMask(t *testing.T) {
	rep := host.Report{
		LogicalCPUs:  16,
		LPECoreCount: 4,
		NonLPEMask:   0x0FFF,
	}
	got := lpeLogicalCPUs(rep)
	want := []int{12, 13, 14, 15}
	if len(got) != len(want) {
		t.Fatalf("lpeLogicalCPUs = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("lpeLogicalCPUs = %v, want %v", got, want)
		}
	}
}

func TestCollectDoctorPreflightDispatchesGuestWHPXAdvice(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("WHPX preflight advice is registered by the Windows-only macOS guest plugin")
	}
	cfg := &config.Config{DataRoot: t.TempDir(), Locale: i18n.EnUS}
	snap := hostsvc.DoctorSnapshot{
		Host: host.Report{
			WHPXCaps: host.WHPXCapabilities{
				KernelIrqchipAvailable: true,
				NestedVirtProperty:     false,
			},
		},
	}
	res := collectDoctorPreflight(context.Background(), cfg, snap)
	want := i18n.T(i18n.EnUS, "core.preflight.whpx_irqchip_advice")
	if len(res.Advices) != 1 || res.Advices[0] != want {
		t.Fatalf("preflight advices = %v, want [%q]", res.Advices, want)
	}
	var out bytes.Buffer
	writeDoctorPreflight(&out, res)
	if !strings.Contains(out.String(), want) {
		t.Fatalf("writeDoctorPreflight output missing advice:\n%s", out.String())
	}
}

func TestWriteDoctorPreflightFormatsWarningsAndAdvices(t *testing.T) {
	var out bytes.Buffer
	writeDoctorPreflight(&out, plugin.PreflightResult{
		Warnings: []string{"  warn one  ", "   "},
		Advices:  []string{"advice one"},
	})
	got := out.String()
	if !strings.Contains(got, "  ! warn one\n") || !strings.Contains(got, "  - advice one\n") {
		t.Fatalf("unexpected preflight output:\n%s", got)
	}
}
