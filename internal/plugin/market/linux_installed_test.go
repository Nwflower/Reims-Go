package market

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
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

// A locally ported Linux build (+linux) can be older than the upstream version
// string while the upstream package is still windows-x64 only. The catalog must
// not offer an update that InstallFromMarket will reject.
func TestCatalogNoUpdateForUninstallableWindowsUpstream(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux-port rule")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/index.json" {
			idx := MarketIndex{
				Schema:    1,
				UpdatedAt: "2026-12-19T00:00:00Z",
				Plugins: []MarketEntry{
					{
						ID:          "reims.coherence",
						Version:     "0.1.0-alpha.29",
						Name:        plugin.LocalizedText{ZhCN: "macOS 应用融合", EnUS: "macOS Coherence"},
						Publisher:   "reiasu2",
						License:     "MIT",
						Channel:     "alpha",
						Kind:        "tool",
						Trust:       plugin.TrustCommunity,
						Tier:        plugin.TierL3,
						Platforms:   []string{"windows-x64"},
						Permissions: []string{"ui:slot", "vm:read", "qmp:write"},
						Engines:     plugin.Engines{PluginAPI: "^1.2.0"},
						DownloadURL: "https://example.invalid/coherence.zip",
						SHA256:      strings.Repeat("a", 64),
					},
					{
						ID:          "local.capture-shortcut",
						Version:     "0.2.2",
						Name:        plugin.LocalizedText{ZhCN: "释放虚拟机输入快捷键", EnUS: "Capture Shortcut"},
						Publisher:   "local",
						License:     "MIT",
						Channel:     "stable",
						Kind:        "tool",
						Trust:       plugin.TrustCommunity,
						Tier:        plugin.TierL1,
						Platforms:   []string{"windows-x64"},
						Permissions: []string{"vm:intent"},
						DownloadURL: "https://example.invalid/capture.zip",
						SHA256:      strings.Repeat("b", 64),
					},
				},
			}
			_ = json.NewEncoder(w).Encode(idx)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	mc := NewMarketClient(MarketClientOptions{
		Layout:                 plugin.NewPluginsLayout(t.TempDir()),
		HostVersion:            "0.3.0",
		URLs:                   []string{srv.URL + "/index.json"},
		AllowInsecureLocalhost: true,
	})
	res := mc.Browse(context.Background(), []plugin.PluginInfo{
		{ID: "reims.coherence", Version: "0.1.0-alpha.28+linux-gtk2"},
		{ID: "local.capture-shortcut", Version: "0.2.1"},
	}, MarketBrowseOptions{IncludeAlpha: true})

	var coherence, capture *MarketCatalogItem
	for i := range res.Items {
		switch res.Items[i].Entry.ID {
		case "reims.coherence":
			coherence = &res.Items[i]
		case "local.capture-shortcut":
			capture = &res.Items[i]
		}
	}
	if coherence == nil || capture == nil {
		t.Fatalf("missing catalog items: %+v", res.Items)
	}
	if !coherence.Installed || !coherence.Compatible {
		t.Fatalf("installed Linux port should show installed+compatible, got installed=%v compat=%v", coherence.Installed, coherence.Compatible)
	}
	if coherence.UpdateAvailable {
		t.Fatal("windows-only upstream over an installed +linux port must not be offered as an update")
	}
	if !capture.UpdateAvailable {
		t.Fatal("declarative L1 plugin on Linux should still report an available update")
	}
	if ups, _ := mc.CheckUpdates(context.Background(), []plugin.PluginInfo{
		{ID: "reims.coherence", Version: "0.1.0-alpha.28+linux-gtk2"},
	}, true, false); len(ups) != 0 {
		t.Fatalf("CheckUpdates must not include an uninstallable Windows upstream: %+v", ups)
	}
}
