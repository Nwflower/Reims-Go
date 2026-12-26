package runtime

import "testing"

func TestStandaloneKindPolicy(t *testing.T) {
	reg := NewKindRegistry()
	for _, kind := range []string{ReimsVMMKind, StambhaKind} {
		spec := specForKindWith(reg, kind)
		if _, ok := reg.Get(kind); ok || !spec.standalone || len(spec.RequiredFiles) == 0 || spec.perKindOnly != (kind == StambhaKind) {
			t.Fatalf("unexpected fallback %q: %+v", kind, spec)
		}
		first := spec.RequiredFiles[0]
		spec.RequiredFiles[0] = "mutated"
		if err := reg.Register(KindSpec{Kind: kind, PluginID: "test.plugin"}); err != nil {
			t.Fatal(err)
		}
		registered := specForKindWith(reg, kind)
		if registered.RequiredFiles[0] != first || registered.perKindOnly != spec.perKindOnly {
			t.Fatalf("registration lost validation policy: %+v", registered)
		}
		if err := validateKindRequiredFiles(t.TempDir(), registered, true); err == nil {
			t.Fatal("empty registration bypassed required files")
		}
	}
	if err := validateKindRequiredFiles(t.TempDir(), specForKindWith(reg, "unknown"), false); err == nil {
		t.Fatal("unregistered kind accepted")
	}
}
