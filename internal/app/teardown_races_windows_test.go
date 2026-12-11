//go:build windows

package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/plugin"
	"golang.org/x/sys/windows"
)

// TestMigrateDataRootPhase3RechecksStambhaLiveState proves that if a built-in
// Stambha VM under source/data/stambha/vms becomes running between Phase 1 and
// Phase 3 (after plugins were shut down), Phase 3 aborts with
// E_DATAROOT_BUSY_VMS before Relocate moves any files.
func TestMigrateDataRootPhase3RechecksStambhaLiveState(t *testing.T) {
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

	// Capture our own live PID + Windows creation time to record a genuinely
	// live Stambha process record during Phase 2 plugin disposal.
	pid := os.Getpid()
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		t.Fatal(err)
	}
	var created, exit, kernel, user windows.Filetime
	err = windows.GetProcessTimes(handle, &created, &exit, &kernel, &user)
	windows.CloseHandle(handle)
	if err != nil {
		t.Fatal(err)
	}
	procJSON, err := json.Marshal(struct {
		PID     int              `json:"pid"`
		Created windows.Filetime `json:"created"`
	}{PID: pid, Created: created})
	if err != nil {
		t.Fatal(err)
	}

	drv := &appSecondDriver{id: "test-driver"}
	a := newDisplayTestApp(t, drv)
	a.cfg = cfg
	a.openDataRoot()

	mgr, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: source, HostVersion: "0.3.0"})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.Registry().Register(plugin.PluginDef{
		Manifest: plugin.Manifest{Schema: 1, ID: "test.migrate.stambha", Version: "1.0.0", Name: plugin.LocalizedText{EnUS: "Stambha Race"}},
		Source:   plugin.SourceBuiltin,
		Trust:    plugin.TrustOfficial,
		Desired:  true,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			sc.OnDispose(func() {
				// Simulate a built-in Stambha VM started between Phase 1 and Phase 3.
				stambhaDir := filepath.Join(cfg.XDGDataDir(), "stambha", "vms", "arm-stambha")
				_ = os.MkdirAll(stambhaDir, 0o755)
				_ = os.WriteFile(filepath.Join(stambhaDir, "stambha.json"), []byte(`{"memory_mib":16384,"cpus":8,"display":true}`), 0o600)
				_ = os.WriteFile(filepath.Join(stambhaDir, "stambha-process.json"), procJSON, 0o600)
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
		t.Fatal("Relocate must not run when Stambha inventory reports a running VM in Phase 3")
		return nil
	})
	var coded *i18n.CodedError
	if !errors.As(err, &coded) || coded.Code != "E_DATAROOT_BUSY_VMS" {
		t.Fatalf("migrateDataRoot err = %v, want E_DATAROOT_BUSY_VMS", err)
	}
}

// TestMigrateDataRootPhase3FailsClosedOnCorruptStambhaProfile proves that even
// if a registered Stambha VM's stambha.json is corrupted/unreadable, Phase 3
// still inspects stambha-process.json and fails closed with E_DATAROOT_BUSY_VMS
// rather than silently skipping the VM.
func TestMigrateDataRootPhase3FailsClosedOnCorruptStambhaProfile(t *testing.T) {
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

	drv := &appSecondDriver{id: "test-driver"}
	a := newDisplayTestApp(t, drv)
	a.cfg = cfg
	a.openDataRoot()

	mgr, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: source, HostVersion: "0.3.0"})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.Registry().Register(plugin.PluginDef{
		Manifest: plugin.Manifest{Schema: 1, ID: "test.migrate.stambha.corrupt", Version: "1.0.0", Name: plugin.LocalizedText{EnUS: "Stambha Corrupt"}},
		Source:   plugin.SourceBuiltin,
		Trust:    plugin.TrustOfficial,
		Desired:  true,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			sc.OnDispose(func() {
				// Corrupt stambha.json without even needing a process record must fail closed.
				stambhaDir := filepath.Join(cfg.XDGDataDir(), "stambha", "vms", "corrupt-stambha")
				_ = os.MkdirAll(stambhaDir, 0o755)
				_ = os.WriteFile(filepath.Join(stambhaDir, "stambha.json"), []byte("{corrupt"), 0o600)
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
		t.Fatal("Relocate must not run when a Stambha VM profile is unreadable/corrupt in Phase 3")
		return nil
	})
	var coded *i18n.CodedError
	if !errors.As(err, &coded) || coded.Code != "E_DATAROOT_BUSY_VMS" {
		t.Fatalf("migrateDataRoot err = %v, want E_DATAROOT_BUSY_VMS", err)
	}
}
