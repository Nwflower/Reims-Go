package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/plugin"
)

// TestMigrateDataRootPhase3RechecksThirdPartyDriverLiveState proves that if an
// installed third-party external guest-driver plugin has a VM started between
// Phase 1 and Phase 3 (after plugins were shut down in Phase 2), Phase 3 boots
// an isolated ephemeral check against external guest drivers, detects the
// running VM, terminates the ephemeral sidecar, and aborts with
// E_DATAROOT_BUSY_VMS before Relocate moves any files.
func TestMigrateDataRootPhase3RechecksThirdPartyDriverLiveState(t *testing.T) {
	base := t.TempDir()
	t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(base, "location.json"))
	for _, key := range []string{"REIMS_GO_DATA_ROOT", "REIMS_CTL_CONFIG_DIR", "REIMS_CTL_DATA_DIR"} {
		t.Setenv(key, "")
	}
	source := folderTestDir(t, base, "old")
	target := folderTestDir(t, base, "new")
	cfg := &config.Config{DataRoot: source, Locale: i18n.EnUS}
	if err := cfg.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	if err := config.Save("", cfg); err != nil {
		t.Fatal(err)
	}
	if err := config.SaveLocation(source); err != nil {
		t.Fatal(err)
	}

	// Build a minimal real L3 external guest-driver sidecar whose driver/list
	// reads VM power state from stateFile so OnDispose can flip it from
	// "stopped" to "running" between Phase 1 and Phase 3.
	pluginDir := filepath.Join(base, "ext-driver-plugin")
	binDir := filepath.Join(pluginDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stateFile := filepath.Join(base, "ext-vm-state.txt")
	if err := os.WriteFile(stateFile, []byte("stopped"), 0o600); err != nil {
		t.Fatal(err)
	}
	binName := "extdriver"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(binDir, binName)
	srcDir := filepath.Join(base, "ext-driver-src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stateFileJSON, _ := json.Marshal(stateFile)
	driverSrc := `package main

import (
	"context"
	"encoding/json"
	"os"
	"strings"

	"github.com/Nwflower/reims-go/pkg/pluginsdk"
)

func main() {
	srv := pluginsdk.New()
	srv.Handle("driver/list", func(_ context.Context, _ json.RawMessage) (any, error) {
		raw, err := os.ReadFile(` + string(stateFileJSON) + `)
		state := "stopped"
		if err == nil {
			state = strings.TrimSpace(string(raw))
		}
		return map[string]any{
			"vms": []map[string]any{{
				"name":   "ext-linux",
				"state":  state,
				"cpus":   2,
				"memory": "4G",
			}},
		}, nil
	})
	_ = srv.Serve(context.Background())
}
`
	if err := os.WriteFile(filepath.Join(srcDir, "main.go"), []byte(driverSrc), 0o600); err != nil {
		t.Fatal(err)
	}
	buildCmd := exec.Command("go", "build", "-o", binPath, filepath.Join(srcDir, "main.go"))
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build test external driver sidecar: %v\n%s", err, string(out))
	}

	manifest := map[string]any{
		"schema":      1,
		"id":          "community.test.extdriver",
		"version":     "1.0.0",
		"name":        map[string]string{"en-US": "Test External Driver"},
		"description": map[string]string{"en-US": "Migration Phase 3 test driver"},
		"tier":        "sidecar",
		"entry":       map[string]string{"sidecar": "bin/" + binName},
		"permissions": []string{"driver:vm", "process:spawn"},
		"contributes": map[string]any{
			"guestDrivers": []map[string]any{{
				"id":           "community.test.extdriver.vm",
				"name":         map[string]string{"en-US": "Ext VM"},
				"runtimeKind":  "external",
				"capabilities": []string{"lifecycle"},
			}},
		},
	}
	manBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.json"), manBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	// Register the external driver as an enabled dev link in source/plugins/state.json.
	setupMgr, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: source, HostVersion: "0.3.0"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := setupMgr.LinkDev(context.Background(), pluginDir); err != nil {
		setupMgr.Close()
		t.Fatal(err)
	}
	if err := setupMgr.Enable(context.Background(), "community.test.extdriver", true); err != nil {
		setupMgr.Close()
		t.Fatal(err)
	}
	setupMgr.MarkBootComplete()
	setupMgr.Close()

	// Wire App with a Phase 2 OnDispose hook that flips the third-party driver's
	// VM to "running" right between Phase 1 preflight and Phase 3 lock re-acquire.
	drv := &appSecondDriver{id: "test-driver"}
	a := newDisplayTestApp(t, drv)
	a.cfg = cfg
	a.openDataRoot()

	mgr, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: source, HostVersion: "0.3.0"})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.Registry().Register(plugin.PluginDef{
		Manifest: plugin.Manifest{Schema: 1, ID: "test.migrate.ext.race", Version: "1.0.0", Name: plugin.LocalizedText{EnUS: "Ext Race"}},
		Source:   plugin.SourceBuiltin,
		Trust:    plugin.TrustOfficial,
		Desired:  true,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			sc.OnDispose(func() {
				_ = os.WriteFile(stateFile, []byte("running"), 0o600)
			})
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	mgr.Registry().Reconcile(context.Background())
	a.mu.Lock()
	a.pluginMgr = mgr
	a.mu.Unlock()

	err = a.migrateDataRoot(target, func(context.Context, string, string) error {
		t.Fatal("Relocate must not run when an external third-party driver reports a running VM in Phase 3")
		return nil
	})
	var coded *i18n.CodedError
	if !errors.As(err, &coded) || coded.Code != "E_DATAROOT_BUSY_VMS" {
		t.Fatalf("migrateDataRoot err = %v, want E_DATAROOT_BUSY_VMS", err)
	}
}
