package plugin

import (
	"slices"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/plugin/uplink"
)

func networkProviderManifest(mutate func(*Manifest)) Manifest {
	m := Manifest{
		Schema: 1, ID: "vendor.proxy", Version: "1.0.0", Name: LocalizedText{EnUS: "Proxy"},
		Entry: Entry{Sidecar: "bin/proxy.exe"}, Permissions: []string{"vm:network"},
		Contributes: Contributes{NetworkProviders: []uplink.Contribution{
			{ID: "socks", Title: LocalizedText{EnUS: "SOCKS gateway"}},
		}},
	}
	if mutate != nil {
		mutate(&m)
	}
	return m
}

func TestValidateManifestNetworkProviders(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(*Manifest)
		wantErr string
	}{
		{"valid", nil, ""},
		{"no sidecar", func(m *Manifest) { m.Entry.Sidecar = "" }, "entry.sidecar"},
		{"no permission", func(m *Manifest) { m.Permissions = nil }, `"vm:network"`},
		{"bad id", func(m *Manifest) { m.Contributes.NetworkProviders[0].ID = "So/cks" }, "invalid network provider id"},
		{"no title", func(m *Manifest) { m.Contributes.NetworkProviders[0].Title = LocalizedText{} }, "localized title"},
		{"duplicate", func(m *Manifest) {
			m.Contributes.NetworkProviders = append(m.Contributes.NetworkProviders, m.Contributes.NetworkProviders[0])
		}, "duplicate network provider"},
		{"too many", func(m *Manifest) {
			for _, id := range []string{"a", "b", "c", "d"} {
				m.Contributes.NetworkProviders = append(m.Contributes.NetworkProviders, uplink.Contribution{ID: id, Title: LocalizedText{EnUS: id}})
			}
		}, "too many network providers"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateManifest(networkProviderManifest(tc.mutate), "", false)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("ValidateManifest: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("ValidateManifest error = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

func TestNetworkPermissionIsHighRiskAndDeclaresNetworkAndVMRisk(t *testing.T) {
	if got := ClassifyPermission("vm:network"); got != PermHigh {
		t.Fatalf("vm:network level = %s, want high", got)
	}
	m := networkProviderManifest(func(m *Manifest) { m.Permissions = nil })
	risks := ManifestRisks(m, TierL4)
	if !slices.Contains(risks, RiskNetwork) || !slices.Contains(risks, RiskVM) {
		t.Fatalf("a network provider must report network and VM risks, got %v", risks)
	}
}

func TestSidecarHoldBlocksIdleReclaimUntilReleased(t *testing.T) {
	sup := NewSidecarSupervisor(SidecarOptions{PluginID: "vendor.proxy"})
	sup.Hold()() // no running instance: nothing to hold
	inst := &sidecarInstance{}
	sup.cur = inst
	first, second := sup.Hold(), sup.Hold()
	first()
	first()
	if got := inst.inFlight.Load(); got != 1 {
		t.Fatalf("holds after one release (twice) = %d, want 1", got)
	}
	second()
	if got := inst.inFlight.Load(); got != 0 {
		t.Fatalf("holds after all releases = %d, want 0", got)
	}
}
