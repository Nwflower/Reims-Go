package plugin

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/pkg/pluginproto"
)

func networkProviderManifest(mutate func(*Manifest)) Manifest {
	m := Manifest{
		Schema: 1, ID: "vendor.proxy", Version: "1.0.0", Name: LocalizedText{EnUS: "Proxy"},
		Entry: Entry{Sidecar: "bin/proxy.exe"}, Permissions: []string{"vm:network"},
		Contributes: Contributes{NetworkProviders: []NetworkProviderContribution{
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
				m.Contributes.NetworkProviders = append(m.Contributes.NetworkProviders, NetworkProviderContribution{ID: id, Title: LocalizedText{EnUS: id}})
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

func TestParseNetworkProviderRef(t *testing.T) {
	if p, id, ok := ParseNetworkProviderRef(NetworkProviderRef("vendor.proxy", "socks")); !ok || p != "vendor.proxy" || id != "socks" {
		t.Fatalf("round trip = %q %q %v", p, id, ok)
	}
	for _, bad := range []string{"", "vendor.proxy", "/socks", "vendor.proxy/", "Vendor.Proxy/socks", "vendor.proxy/so/cks", "../x/socks"} {
		if _, _, ok := ParseNetworkProviderRef(bad); ok {
			t.Fatalf("ParseNetworkProviderRef(%q) accepted an invalid ref", bad)
		}
	}
}

type recordingProvider struct{ attached, detached []string }

func (p *recordingProvider) Attach(_ context.Context, req pluginproto.NetworkAttachParams) error {
	p.attached = append(p.attached, req.Ref.Name)
	return nil
}

func (p *recordingProvider) Detach(_ context.Context, req pluginproto.NetworkDetachParams) error {
	p.detached = append(p.detached, req.Ref.Name)
	return nil
}

func TestNetworkProvidersLeaveWithTheirScope(t *testing.T) {
	reg := NewRegistry(nil)
	b := newScope("vendor.b", reg)
	a := newScope("vendor.a", reg)
	reg.RegisterNetworkProvider(b, NetworkProviderContribution{ID: "wg", Title: LocalizedText{EnUS: "WireGuard"}}, &recordingProvider{})
	reg.RegisterNetworkProvider(a, NetworkProviderContribution{ID: "socks", Title: LocalizedText{EnUS: "SOCKS"}}, &recordingProvider{})
	reg.RegisterNetworkProvider(a, NetworkProviderContribution{ID: "", Title: LocalizedText{EnUS: "ignored"}}, &recordingProvider{})

	var refs []string
	for _, p := range reg.NetworkProviders() {
		refs = append(refs, p.Ref)
		if p.Contribution.PluginID == "" {
			t.Fatalf("provider %s lost its plugin ID", p.Ref)
		}
	}
	if !slices.Equal(refs, []string{"vendor.a/socks", "vendor.b/wg"}) {
		t.Fatalf("providers = %v", refs)
	}
	a.Dispose()
	if _, ok := reg.NetworkProvider("vendor.a/socks"); ok {
		t.Fatal("a disposed plugin's provider must disappear")
	}
	if _, ok := reg.NetworkProvider("vendor.b/wg"); !ok {
		t.Fatal("another plugin's provider must stay")
	}
}

func TestSidecarHoldBlocksIdleReclaimUntilReleased(t *testing.T) {
	sup := NewSidecarSupervisor(SidecarOptions{PluginID: "vendor.proxy"})
	first, second := sup.Hold(), sup.Hold()
	first()
	first()
	sup.mu.Lock()
	holds := sup.holds
	sup.mu.Unlock()
	if holds != 1 {
		t.Fatalf("holds after one release (twice) = %d, want 1", holds)
	}
	second()
	sup.mu.Lock()
	holds = sup.holds
	sup.mu.Unlock()
	if holds != 0 {
		t.Fatalf("holds after all releases = %d, want 0", holds)
	}
}

func TestSidecarNetworkProviderSkipsDetachWhenSidecarIsGone(t *testing.T) {
	sup := NewSidecarSupervisor(SidecarOptions{PluginID: "vendor.proxy"})
	p := newSidecarNetworkProvider(sup)
	ref := pluginproto.VMRef{DriverID: "builtin.driver.reims-macos", Name: "Lab"}
	release := sup.Hold()
	p.holds[networkHoldKey(ref)] = release
	// Detach must not start a stopped Sidecar, and must still drop its hold.
	if err := p.Detach(context.Background(), pluginproto.NetworkDetachParams{ProviderID: "socks", Ref: ref}); err != nil {
		t.Fatalf("Detach: %v", err)
	}
	if sup.IsRunning() {
		t.Fatal("Detach started the Sidecar")
	}
	sup.mu.Lock()
	holds := sup.holds
	sup.mu.Unlock()
	if holds != 0 || len(p.holds) != 0 {
		t.Fatalf("hold leaked after detach: supervisor=%d provider=%d", holds, len(p.holds))
	}
}
