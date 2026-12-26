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

// TestMigrateDataRootPhase3FailsClosedWhenExternalDriverUnreadableAndSkipsNonDriverStartup
// proves two Phase 3 external-driver safety invariants:
//  1. Unrelated enabled external plugins (even with activation=["onStartup"])
//     are filtered out via ExternalFilter before the first Reconcile and never
//     spawn while holding final migration locks.
//  2. If an external guest-driver plugin observed in Phase 1 becomes unreadable
//     (corrupt plugin.json) before Phase 3 reloads it, Phase 3 fails closed
//     with E_DATAROOT_VM_INVENTORY instead of silently proceeding to Relocate.
func TestMigrateDataRootPhase3FailsClosedWhenExternalDriverUnreadableAndSkipsNonDriverStartup(t *testing.T) {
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

	binName := "helper"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}

	// Build a minimal sidecar that records a marker file whenever started.
	startupMarker := filepath.Join(base, "nondriver-started.txt")
	markerJSON, _ := json.Marshal(startupMarker)
	nonDriverSrcDir := filepath.Join(base, "nondriver-src")
	if err := os.MkdirAll(nonDriverSrcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	nonDriverSrc := `package main

import (
	"context"
	"encoding/json"
	"os"
	"strings"

	"github.com/Nwflower/reims-go/pkg/pluginsdk"
)

func main() {
	if strings.Contains(strings.ToLower(os.Args[0]), "nondriver") {
		_ = os.WriteFile(` + string(markerJSON) + `, []byte("started"), 0o600)
	}
	srv := pluginsdk.New()
	srv.Handle("driver/list", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"vms": []any{}}, nil
	})
	_ = srv.Serve(context.Background())
}
`
	if err := os.WriteFile(filepath.Join(nonDriverSrcDir, "main.go"), []byte(nonDriverSrc), 0o600); err != nil {
		t.Fatal(err)
	}
	nonDriverDir := filepath.Join(base, "nondriver-plugin")
	if err := os.MkdirAll(filepath.Join(nonDriverDir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	nonDriverBin := filepath.Join(nonDriverDir, "bin", binName)
	if out, err := exec.Command("go", "build", "-o", nonDriverBin, filepath.Join(nonDriverSrcDir, "main.go")).CombinedOutput(); err != nil {
		t.Fatalf("build non-driver sidecar: %v\n%s", err, string(out))
	}
	nonDriverManifest, _ := json.MarshalIndent(map[string]any{
		"schema":      1,
		"id":          "community.test.nondriver",
		"version":     "1.0.0",
		"name":        map[string]string{"en-US": "Non-Driver Startup Plugin"},
		"description": map[string]string{"en-US": "Should not start during migration"},
		"tier":        "sidecar",
		"activation":  []string{"onStartup"},
		"entry":       map[string]string{"sidecar": "bin/" + binName},
		"permissions": []string{"vm:read"},
	}, "", "  ")
	if err := os.WriteFile(filepath.Join(nonDriverDir, "plugin.json"), nonDriverManifest, 0o600); err != nil {
		t.Fatal(err)
	}

	// Build a second external guest-driver plugin whose plugin.json will be
	// corrupted in Phase 2 after Phase 1 records it.
	drvDir := filepath.Join(base, "ext-driver-corrupt")
	if err := os.MkdirAll(filepath.Join(drvDir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	drvBin := filepath.Join(drvDir, "bin", binName)
	// Reuse the already-compiled binary bytes as a valid PE/ELF sidecar entry.
	binBytes, err := os.ReadFile(nonDriverBin)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(drvBin, binBytes, 0o755); err != nil {
		t.Fatal(err)
	}
	drvManifest, _ := json.MarshalIndent(map[string]any{
		"schema":      1,
		"id":          "community.test.corruptdriver",
		"version":     "1.0.0",
		"name":        map[string]string{"en-US": "Corrupt Driver"},
		"description": map[string]string{"en-US": "Becomes unreadable in Phase 2"},
		"tier":        "sidecar",
		"entry":       map[string]string{"sidecar": "bin/" + binName},
		"permissions": []string{"driver:vm", "process:spawn"},
		"contributes": map[string]any{
			"guestDrivers": []map[string]any{{
				"id":           "community.test.corruptdriver.vm",
				"name":         map[string]string{"en-US": "Corrupt VM"},
				"runtimeKind":  "external",
				"capabilities": []string{"lifecycle"},
			}},
		},
	}, "", "  ")
	drvManifestPath := filepath.Join(drvDir, "plugin.json")
	if err := os.WriteFile(drvManifestPath, drvManifest, 0o600); err != nil {
		t.Fatal(err)
	}

	setupMgr, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: source, HostVersion: "0.3.0"})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct{ dir, id string }{
		{nonDriverDir, "community.test.nondriver"},
		{drvDir, "community.test.corruptdriver"},
	} {
		if _, err := setupMgr.LinkDev(context.Background(), item.dir); err != nil {
			setupMgr.Close()
			t.Fatal(err)
		}
		if err := setupMgr.Enable(context.Background(), item.id, true); err != nil {
			setupMgr.Close()
			t.Fatal(err)
		}
	}
	setupMgr.MarkBootComplete()
	setupMgr.Close()
	// Remove any marker created during LinkDev/Enable before testing Phase 3.
	_ = os.Remove(startupMarker)

	// Part 1: Verify activeExternalGuestDrivers reads purely from in-memory
	// registry metadata without ever invoking inUseChecker (no unbounded RPCs).
	snapMgr, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: source, HostVersion: "0.3.0"})
	if err != nil {
		t.Fatal(err)
	}
	if err := snapMgr.LoadExternal(); err != nil {
		snapMgr.Close()
		t.Fatal(err)
	}
	snapMgr.Registry().SetInUseChecker(func(string) (bool, string, error) {
		panic("activeExternalGuestDrivers must not invoke inUseChecker / driver RPCs")
	})
	a := &App{cfg: cfg, pluginGeneration: pluginGeneration{pluginMgr: snapMgr}}
	reqDrivers := a.activeExternalGuestDrivers()
	snapMgr.MarkBootComplete()
	snapMgr.Close()
	a.pluginMgr = nil
	if got := reqDrivers["community.test.corruptdriver"]; len(got) != 1 || got[0] != "community.test.corruptdriver.vm" {
		t.Fatalf("activeExternalGuestDrivers = %+v, want community.test.corruptdriver -> [community.test.corruptdriver.vm]", reqDrivers)
	}

	// Part 1a: safeMode=true skips external activation cleanly.
	if err := a.checkExternalDriversStopped(context.Background(), i18n.EnUS, cfg, nil, true); err != nil {
		t.Fatalf("checkExternalDriversStopped in safeMode err = %v, want nil", err)
	}
	if _, statErr := os.Stat(startupMarker); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("unrelated onStartup non-driver plugin spawned in safeMode (statErr=%v)", statErr)
	}

	// Part 1b: With safeMode=false and a valid external driver, Reconcile runs
	// for the guest driver while ExternalFilter prevents the unrelated onStartup
	// non-driver plugin from ever being activated or spawned.
	if err := a.checkExternalDriversStopped(context.Background(), i18n.EnUS, cfg, reqDrivers, false); err != nil {
		t.Fatalf("checkExternalDriversStopped with stopped driver err = %v, want nil", err)
	}
	if _, statErr := os.Stat(startupMarker); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("unrelated onStartup non-driver plugin spawned during Reconcile (statErr=%v)", statErr)
	}

	// Part 2a: Replace the dev-linked driver's plugin.json with a VALID manifest
	// that renames/drops the original guestDriver ID; Phase 3 must fail closed
	// with E_DATAROOT_VM_INVENTORY because the Phase 1 driver ID disappeared.
	renamedManifest, _ := json.MarshalIndent(map[string]any{
		"schema":      1,
		"id":          "community.test.corruptdriver",
		"version":     "1.0.0",
		"name":        map[string]string{"en-US": "Renamed Driver"},
		"description": map[string]string{"en-US": "Drops original driver ID"},
		"tier":        "sidecar",
		"entry":       map[string]string{"sidecar": "bin/" + binName},
		"permissions": []string{"driver:vm", "process:spawn"},
		"contributes": map[string]any{
			"guestDrivers": []map[string]any{{
				"id":           "community.test.corruptdriver.other",
				"name":         map[string]string{"en-US": "Other VM"},
				"runtimeKind":  "external",
				"capabilities": []string{"lifecycle"},
			}},
		},
	}, "", "  ")
	if err := os.WriteFile(drvManifestPath, renamedManifest, 0o600); err != nil {
		t.Fatal(err)
	}
	err = a.checkExternalDriversStopped(context.Background(), i18n.EnUS, cfg, reqDrivers, false)
	var coded *i18n.CodedError
	if !errors.As(err, &coded) || coded.Code != "E_DATAROOT_VM_INVENTORY" {
		t.Fatalf("checkExternalDriversStopped with missing Phase 1 driver ID err = %v, want E_DATAROOT_VM_INVENTORY", err)
	}

	// Part 2b: Restore the original driver manifest and register a SECOND
	// external plugin claiming the exact same guestDriver ID; Phase 3 must fail
	// closed with E_DATAROOT_VM_INVENTORY on driver ownership collision.
	if err := os.WriteFile(drvManifestPath, drvManifest, 0o600); err != nil {
		t.Fatal(err)
	}
	dupDir := filepath.Join(base, "ext-driver-dup")
	if err := os.MkdirAll(filepath.Join(dupDir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dupDir, "bin", binName), binBytes, 0o755); err != nil {
		t.Fatal(err)
	}
	dupManifest, _ := json.MarshalIndent(map[string]any{
		"schema":      1,
		"id":          "community.test.dupdriver",
		"version":     "1.0.0",
		"name":        map[string]string{"en-US": "Duplicate Driver"},
		"description": map[string]string{"en-US": "Claims same driver ID"},
		"tier":        "sidecar",
		"entry":       map[string]string{"sidecar": "bin/" + binName},
		"permissions": []string{"driver:vm", "process:spawn"},
		"contributes": map[string]any{
			"guestDrivers": []map[string]any{{
				"id":           "community.test.corruptdriver.vm",
				"name":         map[string]string{"en-US": "Shadowed VM"},
				"runtimeKind":  "external",
				"capabilities": []string{"lifecycle"},
			}},
		},
	}, "", "  ")
	if err := os.WriteFile(filepath.Join(dupDir, "plugin.json"), dupManifest, 0o600); err != nil {
		t.Fatal(err)
	}
	dupMgr, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: source, HostVersion: "0.3.0"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dupMgr.LinkDev(context.Background(), dupDir); err != nil {
		dupMgr.Close()
		t.Fatal(err)
	}
	if err := dupMgr.Enable(context.Background(), "community.test.dupdriver", true); err != nil {
		dupMgr.Close()
		t.Fatal(err)
	}
	dupMgr.MarkBootComplete()
	dupMgr.Close()

	err = a.checkExternalDriversStopped(context.Background(), i18n.EnUS, cfg, reqDrivers, false)
	coded = nil
	if !errors.As(err, &coded) || coded.Code != "E_DATAROOT_VM_INVENTORY" {
		t.Fatalf("checkExternalDriversStopped with duplicate driver ID err = %v, want E_DATAROOT_VM_INVENTORY", err)
	}

	// Part 2c: Corrupt the driver's plugin.json; Phase 3 must fail closed with
	// E_DATAROOT_VM_INVENTORY and still never start the non-driver plugin.
	if err := os.WriteFile(drvManifestPath, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	err = a.checkExternalDriversStopped(context.Background(), i18n.EnUS, cfg, reqDrivers, false)
	coded = nil
	if !errors.As(err, &coded) || coded.Code != "E_DATAROOT_VM_INVENTORY" {
		t.Fatalf("checkExternalDriversStopped with unreadable Phase 1 driver err = %v, want E_DATAROOT_VM_INVENTORY", err)
	}
	if _, statErr := os.Stat(startupMarker); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("unrelated onStartup non-driver plugin was spawned during Phase 3 migration check (statErr=%v)", statErr)
	}
	_ = target
}
