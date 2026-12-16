package startprep

import (
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

func TestCheckWHPX(t *testing.T) {
	pZh := &Prep{cfg: config.Config{Locale: i18n.ZhCN}}
	pEn := &Prep{cfg: config.Config{Locale: i18n.EnUS}}

	if err := pZh.CheckWHPX(host.Report{WHPX: host.WHPXReady}); err != nil {
		t.Fatalf("WHPXReady should pass, got %v", err)
	}
	if err := pZh.CheckWHPX(host.Report{WHPX: host.WHPXHypervisorOff}); err == nil || !strings.Contains(err.Error(), "VMware") {
		t.Fatalf("WHPXHypervisorOff (zh-CN) = %v", err)
	}
	if err := pEn.CheckWHPX(host.Report{WHPX: host.WHPXHypervisorOff}); err == nil || !strings.Contains(err.Error(), "VMware") {
		t.Fatalf("WHPXHypervisorOff (en-US) = %v", err)
	}
	if err := pZh.CheckWHPX(host.Report{WHPX: host.WHPXNoHypervisor}); err == nil || !strings.Contains(err.Error(), "hypervisorlaunchtype") {
		t.Fatalf("WHPXNoHypervisor (zh-CN) = %v", err)
	}
	if err := pEn.CheckWHPX(host.Report{WHPX: host.WHPXNoHypervisor}); err == nil || !strings.Contains(err.Error(), "unrelated to disk space") {
		t.Fatalf("WHPXNoHypervisor (en-US) = %v", err)
	}
	if err := pZh.CheckWHPX(host.Report{WHPX: host.WHPXMissing}); err == nil || !strings.Contains(err.Error(), "WHPX") {
		t.Fatalf("WHPXMissing (zh-CN) = %v", err)
	}
	if err := pEn.CheckWHPX(host.Report{WHPX: host.WHPXUnsupported}); err == nil || !strings.Contains(err.Error(), "1803") {
		t.Fatalf("WHPXUnsupported (en-US) = %v", err)
	}
}

func TestIsRecoveryMarkerActive(t *testing.T) {
	dir := t.TempDir()
	if IsRecoveryMarkerActive(dir) {
		t.Fatal("empty marker must not be active")
	}
	for _, state := range []string{"want", "on"} {
		WriteRecoveryMarker(dir, state)
		if !IsRecoveryMarkerActive(dir) {
			t.Fatalf("marker %q should be active", state)
		}
	}
	WriteRecoveryMarker(dir, "restore")
	if IsRecoveryMarkerActive(dir) {
		t.Fatal("marker \"restore\" (exiting recovery) must not be treated as active recovery")
	}
}

func TestNeedsProbedWHPXCompatChecksCapability(t *testing.T) {
	win11NoNested := host.Report{
		WHPXCaps: host.WHPXCapabilities{
			KernelIrqchipAvailable: true,
			NestedVirtProperty:     false,
			NestedVirtProbeError:   "0x80370302",
		},
	}

	withoutCap := &Prep{}
	if !withoutCap.needsProbedWHPXCompat(win11NoNested, reims.VMDetail{}) {
		t.Fatal("runtime without nested-virt-nonfatal capability must apply kernel-irqchip=off fallback")
	}
	if withoutCap.needsProbedWHPXCompat(win11NoNested, reims.VMDetail{ExtraArgs: "-machine kernel-irqchip=off"}) {
		t.Fatal("VM with explicit kernel-irqchip arg must not be rewritten")
	}

	withCap := &Prep{
		Runtime: rt.Installed{
			Manifest: rt.Manifest{Capabilities: []string{"nested-virt-nonfatal"}},
		},
	}
	if withCap.needsProbedWHPXCompat(win11NoNested, reims.VMDetail{}) {
		t.Fatal("runtime declaring nested-virt-nonfatal capability must skip kernel-irqchip=off fallback")
	}
}
