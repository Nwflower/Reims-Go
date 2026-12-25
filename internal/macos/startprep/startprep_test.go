package startprep

import (
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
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

func TestCheckVirtualizationKVM(t *testing.T) {
	pEn := &Prep{cfg: config.Config{Locale: i18n.EnUS}}
	ready := host.Report{OS: "linux", Arch: "amd64", WHPX: host.WHPXUnsupported, KVM: host.KVMReady, Capabilities: host.Capabilities{Provider: host.ProviderKVM}}
	if err := pEn.CheckVirtualization(ready); err != nil {
		t.Fatalf("KVM ready should pass, got %v", err)
	}
	for _, state := range []host.KVMState{host.KVMMissing, host.KVMPermission, host.KVMNoVirt} {
		rep := ready
		rep.KVM = state
		if err := pEn.CheckVirtualization(rep); err == nil || strings.Contains(err.Error(), "WHPX") || strings.Contains(err.Error(), "1803") {
			t.Fatalf("KVM %s = %v", state, err)
		}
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
