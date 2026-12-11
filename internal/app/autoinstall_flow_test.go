package app

import (
	"context"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/macos/guest"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
)

func TestListAutoInstallersZeroResidueWhenDisabled(t *testing.T) {
	a := &App{cfg: &config.Config{DataRoot: t.TempDir()}}
	mgr, err := plugin.NewManager(plugin.ManagerOptions{
		DataRoot:    a.cfg.DataRoot,
		HostVersion: "0.3.0",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	a.pluginMgr = mgr

	// Register a mock auto-installer plugin.
	if err := mgr.Registry().Register(plugin.PluginDef{
		Manifest: plugin.Manifest{
			Schema:  1,
			ID:      "test.autoinstall",
			Version: "1.0.0",
			Name:    plugin.LocalizedText{EnUS: "Test AutoInstall"},
			Entry:   plugin.Entry{Sidecar: "bin/auto.exe"},
			Contributes: plugin.Contributes{
				AutoInstallers: []plugin.AutoInstallerContribution{{
					ID:                       "macos-local",
					Title:                    plugin.LocalizedText{EnUS: "macOS Auto-Install"},
					GuestFamilies:            []string{"macos"},
					RequiresOfflineInstaller: true,
				}},
			},
		},
		Source:  plugin.SourceDevLink,
		Trust:   plugin.TrustDev,
		Desired: true,
	}); err != nil {
		t.Fatal(err)
	}
	mgr.Registry().Reconcile(t.Context())

	got := a.ListAutoInstallers("macos")
	if len(got) != 1 || got[0].PluginID != "test.autoinstall" || got[0].SecretSetting != "account_password" {
		t.Fatalf("expected 1 enabled macOS auto-installer, got %+v", got)
	}
	if len(a.ListAutoInstallers("linux")) != 0 {
		t.Fatal("macOS-only auto-installer must not match linux family")
	}

	// Disabling the plugin removes the contribution with zero residue.
	if err := mgr.Registry().SetDesired(t.Context(), "test.autoinstall", false); err != nil {
		t.Fatal(err)
	}
	mgr.Registry().Reconcile(t.Context())
	if len(a.ListAutoInstallers("macos")) != 0 {
		t.Fatal("disabled auto-installer must leave zero providers")
	}
}

func TestBuiltinAutoInstallDefaultEnabledAndDisableCleansSession(t *testing.T) {
	dataRoot := t.TempDir()
	cfg := config.Default()
	cfg.DataRoot = dataRoot
	a := &App{cfg: cfg, pollWake: make(chan struct{}, 1)}

	var mgr *plugin.Manager
	var err error
	mgr, err = plugin.NewManager(plugin.ManagerOptions{
		DataRoot:    dataRoot,
		HostVersion: "0.3.0",
		HostHandlers: func(pluginID string) map[string]plugin.RPCRequestHandler {
			return a.hostAPISvc().Handlers(mgr, pluginID)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	a.pluginMgr = mgr

	cb := builtin.HostCallbacks{
		GetConfig: func() config.Config { return *cfg },
		GetSetting: func(pluginID, vmName, key string) (any, bool) {
			v, ok := mgr.GetSettings(pluginID, vmName, false)[key]
			return v, ok
		},
		PluginDataDir: mgr.Layout().DataDir,
		PluginLogPath: mgr.Layout().LogPath,
		CallHostAPI:   mgr.CallHostAPI,
	}
	if err := builtin.RegisterAll(mgr.Registry(), cb, mgr.DesiredFor); err != nil {
		t.Fatal(err)
	}
	if err := guest.Register(mgr.Registry(), cb, mgr.DesiredFor); err != nil {
		t.Fatal(err)
	}
	mgr.Registry().OnChange(func() {
		a.stopAgentSessionsForInactivePlugins(mgr)
	})
	mgr.Registry().Reconcile(context.Background())

	// Official built-in auto-installer must be enabled and discoverable by default.
	providers := a.ListAutoInstallers("macos")
	if len(providers) != 1 || providers[0].PluginID != guest.IDAutoInstall {
		t.Fatalf("expected default-enabled %s, got %+v", guest.IDAutoInstall, providers)
	}
	if err := mgr.Broker().Authorize(guest.IDAutoInstall, "qmp:write"); err != nil {
		t.Fatalf("official built-in auto-install plugin must hold qmp:write for DPAPI secret typing: %v", err)
	}

	// Preflight, status, diagnosticSummary, and DPAPI secret storage all work out of the box.
	pf, err := a.PreflightAutoInstall("", driver.BuiltinReimsMacOSDriverID, "demo", "zh-Hans:0")
	if err != nil {
		t.Fatalf("PreflightAutoInstall: %v", err)
	}
	if pf["plugin_id"] != guest.IDAutoInstall {
		t.Fatalf("unexpected preflight response: %+v", pf)
	}
	st, err := a.GetAutoInstallStatus("", driver.BuiltinReimsMacOSDriverID, "demo")
	if err != nil {
		t.Fatalf("GetAutoInstallStatus: %v", err)
	}
	if st["status"] != "idle" {
		t.Fatalf("expected idle status, got %+v", st)
	}
	diag, err := a.GetAutoInstallDiagnosticSummary("", driver.BuiltinReimsMacOSDriverID, "demo")
	if err != nil {
		t.Fatalf("GetAutoInstallDiagnosticSummary: %v", err)
	}
	if diag["status"] != "idle" {
		t.Fatalf("expected idle diagnostic summary, got %+v", diag)
	}

	vmKey := vmKeyForDriver(driver.BuiltinReimsMacOSDriverID, "demo")
	if err := mgr.SetSettings(guest.IDAutoInstall, vmKey, map[string]any{"account_password": "TestPass123"}); err != nil {
		t.Fatalf("SetSettings secret: %v", err)
	}
	secret, err := mgr.SecretSetting(guest.IDAutoInstall, vmKey, "account_password")
	if err != nil || secret != "TestPass123" {
		t.Fatalf("SecretSetting = %q, %v", secret, err)
	}

	// Simulate an active session owned by the built-in auto-install plugin and
	// verify disabling the plugin stops the session and removes all providers.
	a.grantEphemeralVMAccess(guest.IDAutoInstall, vmKey)
	a.grantProtectedPhase(guest.IDAutoInstall, vmKey, driver.PhaseInstaller, 0, true)
	a.beginAgentSession(mgr, guest.IDAutoInstall, driver.VMInfo{
		DriverID: driver.BuiltinReimsMacOSDriverID,
		Name:     "demo",
	}, "Auto-Install", "stage1_boot_recovery", "lock", true)
	if !a.hasActiveAgentSession(vmKey) {
		t.Fatal("expected active agent session before disable")
	}

	if err := mgr.Disable(context.Background(), guest.IDAutoInstall); err != nil {
		t.Fatalf("Disable builtin auto-install: %v", err)
	}
	if len(a.ListAutoInstallers("macos")) != 0 {
		t.Fatal("expected zero auto-installers after disabling builtin plugin")
	}
	if a.hasActiveAgentSession(vmKey) {
		t.Fatal("expected active agent session to be torn down when plugin is disabled")
	}
	if _, ok := a.lookupProtectedPhaseGrant(guest.IDAutoInstall, vmKey); ok {
		t.Fatal("expected protected-phase grant to be revoked when plugin is disabled")
	}

	// Re-enabling restores the built-in provider cleanly.
	if err := mgr.Enable(context.Background(), guest.IDAutoInstall, false); err != nil {
		t.Fatalf("Enable builtin auto-install: %v", err)
	}
	providers = a.ListAutoInstallers("macos")
	if len(providers) != 1 || providers[0].PluginID != guest.IDAutoInstall {
		t.Fatalf("expected %s restored after enable, got %+v", guest.IDAutoInstall, providers)
	}

	// Disabling the plugin must also clear any retained completed overlay (zero residue).
	a.sessions.mu.Lock()
	a.sessions.completedOverlays = map[string]completedOverlayEntry{
		vmKey: {pluginID: guest.IDAutoInstall, driverID: driver.BuiltinReimsMacOSDriverID, vmName: "demo", pid: 4242},
	}
	a.sessions.mu.Unlock()
	if err := mgr.Disable(context.Background(), guest.IDAutoInstall); err != nil {
		t.Fatalf("Disable builtin auto-install (completed overlay cleanup): %v", err)
	}
	if a.isCompletedOverlay(vmKey) {
		t.Fatal("expected completed overlay to be cleared when owning plugin is disabled")
	}
}
