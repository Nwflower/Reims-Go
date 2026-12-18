package market

import (
	"runtime"
	"testing"

	"github.com/Nwflower/reims-go/internal/plugin"
)

// A market entry can keep its upstream windows-x64 tag after the Linux port has
// installed a locally cross-compiled build (reims.agent 0.2.0+linux). The
// catalog must not label an installed, working plugin as incompatible.
func TestCatalogCompatibilityInstalledLinuxBuild(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux-port rule")
	}
	entry := MarketEntry{
		ID:          "reims.agent",
		Version:     "0.1.0",
		Tier:        plugin.TierL3,
		Platforms:   []string{"windows-x64"},
		Permissions: []string{"vm:read", "vm:control", "qmp:write"},
		Engines:     plugin.Engines{PluginAPI: "^1.1.0"},
	}

	// Without a local Linux install the Windows-only L3 entry stays incompatible.
	if ok, _ := catalogCompatibility(entry, "0.2.16", plugin.PluginInfo{}); ok {
		t.Fatal("windows-only L3 entry with no local install should be incompatible")
	}

	// A plain local install that is not a Linux build does not change the verdict.
	if ok, _ := catalogCompatibility(entry, "0.2.16", plugin.PluginInfo{ID: entry.ID, Version: "0.1.0"}); ok {
		t.Fatal("non-linux local build should not relax compatibility")
	}

	// The cross-compiled Linux build turns the entry compatible.
	ok, reason := catalogCompatibility(entry, "0.2.16", plugin.PluginInfo{ID: entry.ID, Version: "0.2.0+linux"})
	if !ok || reason != "" {
		t.Fatalf("installed Linux build should be compatible, got ok=%v reason=%q", ok, reason)
	}
}
