package uplink

import (
	"context"
	"slices"
	"testing"

	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/pkg/pluginproto"
)

func TestParseRef(t *testing.T) {
	if p, id, ok := ParseRef("vendor.proxy/socks"); !ok || p != "vendor.proxy" || id != "socks" {
		t.Fatalf("round trip = %q %q %v", p, id, ok)
	}
	for _, bad := range []string{"", "vendor.proxy", "/socks", "vendor.proxy/", "Vendor.Proxy/socks", "vendor.proxy/so/cks", "../x/socks"} {
		if _, _, ok := ParseRef(bad); ok {
			t.Fatalf("ParseRef(%q) accepted an invalid ref", bad)
		}
	}
}

type stubProvider struct{}

func (stubProvider) Attach(context.Context, pluginproto.NetworkAttachParams) error { return nil }
func (stubProvider) Detach(context.Context, pluginproto.NetworkDetachParams) error { return nil }
func (stubProvider) OwnerPID() int                                                 { return 1 }

func TestSetRemovesOnlyTheDisposedProvider(t *testing.T) {
	var s Set
	title := i18n.LocalizedText{EnUS: "x"}
	removeB := s.AddNetworkProvider("vendor.b", Contribution{ID: "wg", Title: title}, stubProvider{})
	removeA := s.AddNetworkProvider("vendor.a", Contribution{ID: "socks", Title: title}, stubProvider{})
	s.AddNetworkProvider("vendor.a", Contribution{Title: title}, stubProvider{})
	var refs []string
	for _, p := range s.NetworkProviders() {
		refs = append(refs, p.Ref)
		if p.Contribution.PluginID == "" {
			t.Fatalf("provider %s lost its plugin ID", p.Ref)
		}
	}
	if !slices.Equal(refs, []string{"vendor.a/socks", "vendor.b/wg"}) {
		t.Fatalf("providers = %v", refs)
	}
	removeA()
	if _, ok := s.NetworkProvider("vendor.a/socks"); ok {
		t.Fatal("a removed provider must disappear")
	}
	if _, ok := s.NetworkProvider("vendor.b/wg"); !ok {
		t.Fatal("another plugin's provider must stay")
	}
	removeB()
}

type fakeSupervisor struct {
	running          bool
	calls, held, pid int
}

func (f *fakeSupervisor) Call(_ context.Context, _ string, _, result any) error {
	f.calls++
	if res, ok := result.(*pluginproto.NetworkAttachResult); ok {
		res.Listening = true
	}
	return nil
}
func (f *fakeSupervisor) IsRunning() bool { return f.running }
func (f *fakeSupervisor) PID() int        { return f.pid }
func (f *fakeSupervisor) Hold() func() {
	f.held++
	return func() { f.held-- }
}

func TestSidecarHoldsWhileAttachedAndNeverStartsToDetach(t *testing.T) {
	sup := &fakeSupervisor{running: true, pid: 42}
	p := NewSidecar(sup)
	ref := pluginproto.VMRef{DriverID: "builtin.driver.reims-macos", Name: "Lab"}
	for range 2 {
		if err := p.Attach(t.Context(), pluginproto.NetworkAttachParams{ProviderID: "socks", Ref: ref}); err != nil {
			t.Fatal(err)
		}
	}
	if sup.held != 1 || p.OwnerPID() != 42 {
		t.Fatalf("held = %d, owner = %d", sup.held, p.OwnerPID())
	}
	sup.running, sup.calls = false, 0
	if err := p.Detach(t.Context(), pluginproto.NetworkDetachParams{ProviderID: "socks", Ref: ref}); err != nil {
		t.Fatal(err)
	}
	if sup.calls != 0 || sup.held != 0 {
		t.Fatalf("a stopped Sidecar must not be called and the hold must drop: calls=%d held=%d", sup.calls, sup.held)
	}
}

func TestValidateAllowsBuiltinsWithoutSidecar(t *testing.T) {
	list := []Contribution{{ID: "socks", Title: i18n.LocalizedText{EnUS: "x"}}}
	if err := Validate(list, false, "", nil); err != nil {
		t.Fatal(err)
	}
	if err := Validate(list, true, "", []string{Permission}); err == nil {
		t.Fatal("an external provider needs a Sidecar")
	}
}
