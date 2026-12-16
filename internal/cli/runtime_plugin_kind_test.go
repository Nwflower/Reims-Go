package cli

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/plugin"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

func writeTestRuntimeZip(t *testing.T, dst string, files map[string]string) {
	t.Helper()
	f, err := os.Create(dst)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestCLIRuntimeInstallSupportsEnabledPluginKindAndRejectsDisabled(t *testing.T) {
	defer rt.SetDefaultKindRegistry(nil)

	dataRoot := t.TempDir()
	pluginDir := filepath.Join(t.TempDir(), "custom-runtime-plugin")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `{
  "schemaVersion": 1,
  "id": "dev.example.custom-runtime",
  "name": {"en-US": "Custom Runtime"},
  "version": "1.0.0",
  "apiVersion": "1.0",
  "kind": "declarative",
  "contributes": {
    "runtimeKinds": [
      {
        "kind": "custom-emu",
        "name": {"en-US": "Custom Emu"},
        "requiredFiles": ["bin/emu.exe"]
      }
    ]
  }
}`
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}

	layout := plugin.NewPluginsLayout(dataRoot)
	store := plugin.NewStateStore(layout.Root)
	state := &plugin.StateFile{
		Schema:        1,
		DeveloperMode: true,
		Plugins: map[string]*plugin.PluginRecord{
			"dev.example.custom-runtime": {
				ID:      "dev.example.custom-runtime",
				Version: "1.0.0",
				Source:  plugin.SourceDevLink,
				Trust:   plugin.TrustDev,
				DevPath: pluginDir,
				Enabled: true,
			},
		},
	}
	if err := store.Save(state); err != nil {
		t.Fatal(err)
	}

	archive := filepath.Join(t.TempDir(), "custom-emu.zip")
	writeTestRuntimeZip(t, archive, map[string]string{
		"manifest.json": `{"commit":"emu1","kind":"custom-emu","license":"MIT","source_package":"https://example.com/src.tar.gz"}`,
		"bin/emu.exe":   "binary",
	})

	cfg := &config.Config{DataRoot: dataRoot}
	if err := cmdRuntime(cfg, i18n.EnUS, []string{"install", archive}); err != nil {
		t.Fatalf("CLI runtime install for enabled plugin kind failed: %v", err)
	}

	// Disabling the plugin must make CLI fail closed again for that kind.
	state.Plugins["dev.example.custom-runtime"].Enabled = false
	if err := store.Save(state); err != nil {
		t.Fatal(err)
	}
	err := cmdRuntime(cfg, i18n.EnUS, []string{"install", archive})
	if err == nil || !strings.Contains(err.Error(), "not registered") {
		t.Fatalf("expected fail-closed error when plugin is disabled, got %v", err)
	}

	// Re-enabling with an incompatible engines.reims-go requirement must also fail closed.
	state.Plugins["dev.example.custom-runtime"].Enabled = true
	if err := store.Save(state); err != nil {
		t.Fatal(err)
	}
	incompatManifest := strings.Replace(manifest, `"apiVersion": "1.0",`, `"apiVersion": "1.0", "engines": {"reims-go": ">=99.0.0"},`, 1)
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.json"), []byte(incompatManifest), 0o600); err != nil {
		t.Fatal(err)
	}
	err = cmdRuntime(cfg, i18n.EnUS, []string{"install", archive})
	if err == nil || !strings.Contains(err.Error(), "not registered") {
		t.Fatalf("expected fail-closed error for incompatible engines.reims-go plugin, got %v", err)
	}
}
