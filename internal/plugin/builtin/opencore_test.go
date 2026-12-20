package builtin

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/plugin"
)

func TestOpenCoreAssetsPluginProvidesTheCacheService(t *testing.T) {
	reg := plugin.NewRegistry(nil)
	cfg := config.Config{DataRoot: t.TempDir()}
	settings := map[string]any{}
	cb := HostCallbacks{
		GetConfig: func() config.Config { return cfg },
		GetSetting: func(_, _, key string) (any, bool) {
			value, ok := settings[key]
			return value, ok
		},
	}
	if err := RegisterAll(reg, cb, nil); err != nil {
		t.Fatalf("RegisterAll: %v", err)
	}
	reg.Reconcile(context.Background())
	if !reg.IsActive(IDOpenCoreAssets) {
		t.Fatal("expected the OpenCore assets plugin to be active by default")
	}
	raw, ok := reg.LookupService(ServiceOpenCoreAssets)
	if !ok {
		t.Fatalf("service %q was not provided", ServiceOpenCoreAssets)
	}
	svc, ok := raw.(OpenCoreAssetsService)
	if !ok {
		t.Fatalf("service %q has type %T", ServiceOpenCoreAssets, raw)
	}
	if missing := svc.Missing(cfg); len(missing) != 3 {
		t.Fatalf("Missing = %v, want the OpenCore release, OcBinaryData and OVMF", missing)
	}

	// The plugin's own setting turns the pre-fetch off without touching the network.
	settings[OpenCoreAssetsSettingAutoPrepare] = false
	err := svc.Prepare(context.Background(), cfg, "7867384", "reims-util 0.1.0", func(context.Context, string) bool {
		t.Fatal("a disabled auto-prepare must not ask about mirrors")
		return false
	}, nil)
	if err != nil {
		t.Fatalf("Prepare with auto_prepare off: %v", err)
	}

	delete(settings, OpenCoreAssetsSettingAutoPrepare)
	if err := svc.Prepare(context.Background(), cfg, "deadbeef1234", "reims-util 0.2.0", nil, nil); err != nil {
		t.Fatalf("Prepare for an unknown runtime: %v", err)
	}
}

func TestOpenCoreAssetsImportRejectsAPackageThatIsNotPinned(t *testing.T) {
	cfg := config.Config{DataRoot: t.TempDir()}
	path := filepath.Join(t.TempDir(), "OcBinaryData.zip")
	if err := os.WriteFile(path, []byte("not a pinned package"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := importOpenCoreAsset(cfg, path); err == nil {
		t.Fatal("expected an unknown package to be rejected")
	}
	if missing := missingOpenCoreAssets(cfg); len(missing) != 3 {
		t.Fatalf("a rejected package must not fill the cache: %v", missing)
	}
}

func TestOpenCoreMirrorHostsAreDeduplicated(t *testing.T) {
	got := openCoreMirrorHosts([]string{
		"https://gh-proxy.org/https://github.com/a/b.zip",
		"https://gh-proxy.org/https://github.com/c/d.zip",
		"https://ghfast.top/https://github.com/a/b.zip",
	})
	if got != "gh-proxy.org, ghfast.top" {
		t.Fatalf("openCoreMirrorHosts = %q", got)
	}
}

func TestDisablingOpenCoreAssetsRemovesTheService(t *testing.T) {
	reg := plugin.NewRegistry(nil)
	cfg := config.Config{DataRoot: t.TempDir()}
	cb := HostCallbacks{GetConfig: func() config.Config { return cfg }}
	desired := func(id string, def bool) bool {
		if id == IDOpenCoreAssets {
			return false
		}
		return def
	}
	if err := RegisterAll(reg, cb, desired); err != nil {
		t.Fatalf("RegisterAll: %v", err)
	}
	reg.Reconcile(context.Background())
	if reg.IsActive(IDOpenCoreAssets) {
		t.Fatal("the OpenCore assets plugin must stay inactive when disabled")
	}
	if _, ok := reg.LookupService(ServiceOpenCoreAssets); ok {
		t.Fatal("a disabled plugin must leave no service behind")
	}
}
