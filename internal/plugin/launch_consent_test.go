package plugin_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Nwflower/reims-go/internal/plugin"
)

func TestL1RawArgsConsentAcrossUpdates(t *testing.T) {
	mgr := newTrustTestManager(t)
	ctx := context.Background()
	const id = "test.launch"
	install := func(v, val string) *plugin.PluginInfo {
		m := plugin.Manifest{ID: id, Version: v, Name: plugin.LocalizedText{EnUS: "Launch"}, Permissions: []string{"vm:intent", plugin.PermRawLaunchArgs}}
		m.Contributes.RuleHooks = []plugin.RuleHook{{ID: "rtc", Event: plugin.EventVMBeforeStart, Actions: []plugin.RuleAction{{Kind: "append_args", Tokens: []string{"-rtc", val}}}}}
		data, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		zip := makePluginZip(t, map[string][]byte{"plugin.json": data}, nil, false)
		info, err := mgr.InstallLocalArchive(ctx, zip, plugin.PackageInstallOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	first := install("1.0.0", "base=utc")
	if !first.NeedsApproval || first.EntryHash != "" || len(first.RawArgsHash) != 64 || mgr.Enable(ctx, id, false) == nil {
		t.Fatalf("first approval: %+v", first)
	}
	if err := mgr.Enable(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	same := install("1.1.0", "base=utc")
	if !same.Enabled || same.NeedsApproval {
		t.Fatalf("same args: %+v", same)
	}
	changed := install("1.2.0", "base=localtime")
	if changed.Enabled || !changed.NeedsApproval || changed.RawArgsHash == first.RawArgsHash || mgr.Enable(ctx, id, false) == nil {
		t.Fatalf("changed: %+v", changed)
	}
	if mgr.Registry().Hooks().HasSubscribers(plugin.EventVMBeforeStart) {
		t.Fatal("old rule still active")
	}
	if err := mgr.Enable(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	in, err := mgr.Registry().Hooks().DispatchBeforeStart(ctx, plugin.BeforeStartPayload{})
	if err != nil || len(in) != 1 || len(in[0].Args) != 1 || in[0].Args[0].Tokens[1] != "base=localtime" {
		t.Fatalf("%v %v", in, err)
	}
}
