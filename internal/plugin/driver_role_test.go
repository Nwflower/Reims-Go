package plugin

import (
	"strings"
	"testing"
)

func TestReconcileStartIntentsForDriverUsesOwnershipNotPrefix(t *testing.T) {
	const owner = "vendor.guest.macos"
	frag := func(key string) ArgFragment {
		return ArgFragment{Key: key, Tokens: []string{"-drive", "file=" + key + ".img,if=none,id=" + key}, Priority: 1}
	}
	intents := []StartIntent{
		{PluginID: owner, Args: []ArgFragment{frag("owner-disk")}, Env: map[string]string{"REIMS_VGPU_LOG": "debug"}, PostStart: []PostStartAction{{Kind: "qmp.watch_cold_reboot"}}},
		{PluginID: "vendor.other", Args: []ArgFragment{frag("other-disk")}, Env: map[string]string{"REIMS_VGPU_LOG": "other"}},
	}
	ledger := &ArgLedger{Version: 1, Owners: map[string][]ArgFragment{}}
	res := ReconcileStartIntentsForDriver("", ledger, map[string]bool{owner: true, "vendor.other": true}, owner, intents)
	if !strings.Contains(res.ExtraArgs, "owner-disk.img") || strings.Contains(res.ExtraArgs, "other-disk.img") {
		t.Fatalf("extra args = %q; warnings = %+v", res.ExtraArgs, res.Warnings)
	}
	if len(ledger.Owners[owner]) != 1 || !ledger.Owners[owner][0].Builtin {
		t.Fatalf("owner ledger = %+v", ledger.Owners)
	}
	if len(res.PostStart) != 1 {
		t.Fatalf("post start = %+v", res.PostStart)
	}
	foundEnv := false
	for _, env := range res.Env {
		if env == "REIMS_VGPU_LOG=debug" {
			foundEnv = true
		}
	}
	if !foundEnv {
		t.Fatalf("owner env missing: %+v", res.Env)
	}
}
