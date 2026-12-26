package app

import (
	"context"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/control"
	"github.com/Nwflower/reims-go/internal/driver"
	vmlifecycle "github.com/Nwflower/reims-go/internal/lifecycle"
	"github.com/Nwflower/reims-go/internal/macos/guest"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
	rt "github.com/Nwflower/reims-go/internal/runtime"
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
		Secrets:     testSecretStore(),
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
		t.Fatalf("SecretSetting round trip failed: %v", err)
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

func TestSyncRuntimeKindsHandoffOnOwnerDeactivation(t *testing.T) {
	a := &App{cfg: &config.Config{DataRoot: t.TempDir()}}
	mgr, err := plugin.NewManager(plugin.ManagerOptions{
		DataRoot:    a.cfg.DataRoot,
		HostVersion: "0.3.0",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()

	kr := rt.NewKindRegistry()
	defer rt.SetDefaultKindRegistry(nil)

	registerKindPlugin := func(pluginID, ctl string) {
		t.Helper()
		if err := mgr.Registry().Register(plugin.PluginDef{
			Manifest: plugin.Manifest{
				Schema:  1,
				ID:      pluginID,
				Version: "1.0.0",
				Name:    plugin.LocalizedText{EnUS: pluginID},
				Contributes: plugin.Contributes{
					RuntimeKinds: []plugin.RuntimeKindContribution{{
						Kind:              "shared-kind",
						Name:              plugin.LocalizedText{EnUS: pluginID},
						ControlExecutable: ctl,
					}},
				},
			},
			Source:  plugin.SourceDevLink,
			Trust:   plugin.TrustDev,
			Desired: true,
		}); err != nil {
			t.Fatal(err)
		}
	}

	registerKindPlugin("plugin.a", "a-ctl")
	mgr.Registry().Reconcile(t.Context())
	a.syncRuntimeKinds(kr, mgr.Registry())
	spec, ok := kr.Get("shared-kind")
	if !ok || spec.PluginID != "plugin.a" || spec.ControlExecutable != "a-ctl" {
		t.Fatalf("expected plugin.a to own shared-kind, got (%+v, %v)", spec, ok)
	}

	// Register competing plugin.b and deactivate plugin.a; syncRuntimeKinds must
	// unregister stale plugin.a first so plugin.b takes ownership cleanly.
	registerKindPlugin("plugin.b", "b-ctl")
	if err := mgr.Registry().SetDesired(t.Context(), "plugin.a", false); err != nil {
		t.Fatal(err)
	}
	mgr.Registry().Reconcile(t.Context())
	a.syncRuntimeKinds(kr, mgr.Registry())
	spec, ok = kr.Get("shared-kind")
	if !ok || spec.PluginID != "plugin.b" || spec.ControlExecutable != "b-ctl" {
		t.Fatalf("expected plugin.b to take over shared-kind after plugin.a deactivation, got (%+v, %v)", spec, ok)
	}
}

type stubCommunityQEMUDriver struct{ stubMultiVMMacOSDriver }

func (d *stubCommunityQEMUDriver) ID() string { return "community.qemu" }

func TestAutoInstallResolutionRespectsGuestFamilyAndActiveSession(t *testing.T) {
	dataRoot := t.TempDir()
	vmDir := t.TempDir()
	cfg := config.Default()
	cfg.DataRoot = dataRoot
	a := &App{cfg: cfg, pollWake: make(chan struct{}, 4)}

	mgr, err := plugin.NewManager(plugin.ManagerOptions{
		DataRoot:    dataRoot,
		HostVersion: "0.3.0",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	a.pluginMgr = mgr

	var macCalls, linuxCalls []string
	makeEP := func(log *[]string) *stubInProcessAutoInstallEndpoint {
		return &stubInProcessAutoInstallEndpoint{
			onCall: func(method string, _ any) (any, error) {
				*log = append(*log, method)
				if method == "autoinstall/resume" {
					return map[string]any{"status": "running", "stage": "stage2"}, nil
				}
				return map[string]any{"status": "idle"}, nil
			},
		}
	}
	macEP := makeEP(&macCalls)
	linuxEP := makeEP(&linuxCalls)

	registerAuto := func(pluginID, family string, ep *stubInProcessAutoInstallEndpoint) {
		t.Helper()
		if err := mgr.Registry().Register(plugin.PluginDef{
			Manifest: plugin.Manifest{
				Schema:      1,
				ID:          pluginID,
				Version:     "1.0.0",
				Name:        plugin.LocalizedText{EnUS: pluginID},
				Permissions: []string{"vm:read", "vm:screen", "qmp:write", "vm:control"},
				Contributes: plugin.Contributes{
					AutoInstallers: []plugin.AutoInstallerContribution{{
						ID:            family + "-auto",
						Title:         plugin.LocalizedText{EnUS: pluginID},
						GuestFamilies: []string{family},
					}},
				},
			},
			Source:  plugin.SourceBuiltin,
			Trust:   plugin.TrustOfficial,
			Desired: true,
			Activate: func(_ context.Context, sc *plugin.Scope) error {
				sc.Registry().RegisterInProcessEndpoint(sc, ep)
				return nil
			},
		}); err != nil {
			t.Fatal(err)
		}
	}
	registerAuto("test.macos.auto", "macos", macEP)
	registerAuto("test.linux.auto", "linux", linuxEP)

	// Register a non-macOS driver whose VM declares GuestOS.Family = "linux",
	// plus an untagged VM to test ambiguity rejection.
	linuxVM := driver.VMInfo{
		DriverID:  "community.qemu",
		Name:      "ubuntu",
		Directory: vmDir,
		State:     "running",
		Phase:     driver.PhaseInstaller,
		GuestOS:   &driver.GuestOSInfo{Family: "linux"},
	}
	untaggedVM := driver.VMInfo{
		DriverID:  "community.qemu",
		Name:      "unknown-os",
		Directory: vmDir,
		State:     "running",
		Phase:     driver.PhaseInstaller,
	}
	if err := mgr.Registry().Register(plugin.PluginDef{
		Manifest: plugin.Manifest{Schema: 1, ID: "test.driver.qemu", Version: "1.0.0", Name: plugin.LocalizedText{EnUS: "QEMU"}},
		Source:   plugin.SourceBuiltin,
		Trust:    plugin.TrustOfficial,
		Desired:  true,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			sc.Registry().RegisterGuestDriver(sc, "community.qemu", &stubCommunityQEMUDriver{
				stubMultiVMMacOSDriver{vms: []driver.VMInfo{linuxVM, untaggedVM}},
			})
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	mgr.Registry().Reconcile(t.Context())

	router := driver.NewRouter(mgr.Registry(), func() string { return dataRoot })
	a.driverRouter = router
	a.lifecycleSvc = vmlifecycle.New(mgr.Registry(), router, nil)
	a.shell.controlGen = 1
	a.shell.dataRootGen = 1
	a.confirm.emit = func(p ConfirmPrompt) {
		go func() { _ = a.ResolveConfirmRequest(p.ID, true, 0, false) }()
	}

	// Status, Resume, Control-Resume, and Stop on linuxVM must all target test.linux.auto (never test.macos.auto).
	if _, err := a.GetAutoInstallStatus("", "community.qemu", "ubuntu"); err != nil {
		t.Fatalf("GetAutoInstallStatus(linux): %v", err)
	}
	if _, err := a.ResumeAutoInstall("", "community.qemu", "ubuntu"); err != nil {
		t.Fatalf("ResumeAutoInstall(linux): %v", err)
	}
	ctx := control.WithSessionGen(control.WithSession(t.Context(), "sess-linux"), 1)
	if _, err := a.resumeAutoInstallFromControl(ctx, "", "community.qemu", "ubuntu"); err != nil {
		t.Fatalf("resumeAutoInstallFromControl(linux): %v", err)
	}
	if err := a.StopAutoInstall("", "community.qemu", "ubuntu"); err != nil {
		t.Fatalf("StopAutoInstall(linux): %v", err)
	}
	if len(macCalls) != 0 {
		t.Fatalf("macOS auto-installer should not be invoked for linux VM, got calls %v", macCalls)
	}
	if len(linuxCalls) < 4 {
		t.Fatalf("expected status/resume/control-resume/stop on linux auto-installer, got %v", linuxCalls)
	}

	// Explicit pluginID declaring an incompatible guest family must be rejected.
	if _, err := a.GetAutoInstallStatus("test.macos.auto", "community.qemu", "ubuntu"); err == nil || !strings.Contains(err.Error(), "does not support guest family") {
		t.Fatalf("GetAutoInstallStatus(mismatched pluginID) = %v, want guest family mismatch error", err)
	}
	if _, err := a.ResumeAutoInstall("test.macos.auto", "community.qemu", "ubuntu"); err == nil || !strings.Contains(err.Error(), "does not support guest family") {
		t.Fatalf("ResumeAutoInstall(mismatched pluginID) = %v, want guest family mismatch error", err)
	}

	// A single plugin contributing multiple family-specific auto-installers must
	// match its second contribution rather than failing on the first mismatch.
	if err := mgr.Registry().Register(plugin.PluginDef{
		Manifest: plugin.Manifest{
			Schema:  1,
			ID:      "test.multi.auto",
			Version: "1.0.0",
			Name:    plugin.LocalizedText{EnUS: "Multi Auto"},
			Contributes: plugin.Contributes{
				AutoInstallers: []plugin.AutoInstallerContribution{
					{ID: "a-macos", Title: plugin.LocalizedText{EnUS: "macOS"}, GuestFamilies: []string{"macos"}},
					{ID: "b-linux", Title: plugin.LocalizedText{EnUS: "Linux"}, GuestFamilies: []string{"linux"}},
				},
			},
		},
		Source: plugin.SourceBuiltin, Trust: plugin.TrustOfficial, Desired: true,
	}); err != nil {
		t.Fatal(err)
	}
	mgr.Registry().Reconcile(t.Context())
	if _, got, err := a.resolveAutoInstallerProvider("test.multi.auto", "linux"); err != nil || got.ID != "b-linux" {
		t.Fatalf("resolveAutoInstallerProvider(multi, linux) = (%+v, %v), want b-linux", got, err)
	}

	// Ambiguous non-macOS VM without GuestOS.Family or active session must return an error on Stop & list.
	if err := a.StopAutoInstall("", "community.qemu", "unknown-os"); err == nil || !strings.Contains(err.Error(), "specify plugin_id") {
		t.Fatalf("StopAutoInstall(ambiguous) = %v, want ambiguity error", err)
	}
	if _, err := a.listAutoInstallStatuses(""); err == nil || !strings.Contains(err.Error(), "specify plugin_id") {
		t.Fatalf("listAutoInstallStatuses(\"\") with multiple providers = %v, want ambiguity error", err)
	}

	// When an active session exists on untaggedVM, StopAutoInstall resolves its owning plugin automatically.
	linuxBefore := len(linuxCalls)
	a.beginAgentSession(mgr, "test.linux.auto", untaggedVM, "Linux", "stage1", "lock", true)
	if err := a.StopAutoInstall("", "community.qemu", "unknown-os"); err != nil {
		t.Fatalf("StopAutoInstall with active session failed: %v", err)
	}
	if len(linuxCalls) != linuxBefore+1 || linuxCalls[len(linuxCalls)-1] != "autoinstall/stop" {
		t.Fatalf("expected autoinstall/stop on session owner test.linux.auto, got %v", linuxCalls)
	}
}

func TestStartAutoInstallEnforcesRequiresOfflineInstaller(t *testing.T) {
	dataRoot := t.TempDir()
	cfg := config.Default()
	cfg.DataRoot = dataRoot
	a := &App{cfg: cfg, pollWake: make(chan struct{}, 4)}

	mgr, err := plugin.NewManager(plugin.ManagerOptions{
		Secrets:     testSecretStore(),
		DataRoot:    dataRoot,
		HostVersion: "0.3.0",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	a.pluginMgr = mgr

	var startedVMs []string
	ep := &stubInProcessAutoInstallEndpoint{
		onCall: func(method string, params any) (any, error) {
			if method == "autoinstall/start" {
				if m, ok := params.(map[string]any); ok {
					if vmKey, _ := m["vm"].(string); vmKey != "" {
						startedVMs = append(startedVMs, vmKey)
					}
				}
			}
			return map[string]any{"status": "running", "stage": "stage1_boot_recovery"}, nil
		},
	}

	registerProvider := func(id string, requiresOffline bool) {
		t.Helper()
		if err := mgr.Registry().Register(plugin.PluginDef{
			Manifest: plugin.Manifest{
				Schema:      1,
				ID:          id,
				Version:     "1.0.0",
				Name:        plugin.LocalizedText{EnUS: id},
				Permissions: []string{"vm:read", "vm:screen", "qmp:write", "vm:control"},
				Contributes: plugin.Contributes{
					AutoInstallers: []plugin.AutoInstallerContribution{{
						ID:                       id,
						Title:                    plugin.LocalizedText{EnUS: id},
						GuestFamilies:            []string{"macos"},
						RequiresOfflineInstaller: requiresOffline,
						SecretSetting:            "account_password",
					}},
				},
			},
			Source:  plugin.SourceBuiltin,
			Trust:   plugin.TrustOfficial,
			Desired: true,
			Activate: func(_ context.Context, sc *plugin.Scope) error {
				sc.Registry().RegisterInProcessEndpoint(sc, ep)
				return nil
			},
		}); err != nil {
			t.Fatal(err)
		}
	}
	registerProvider("test.macos.offline", true)
	registerProvider("test.macos.any", false)

	vms := []driver.VMInfo{
		{
			DriverID:  driver.BuiltinReimsMacOSDriverID,
			Name:      "local-dmg",
			State:     "running",
			Directory: t.TempDir(),
			DriverData: map[string]any{
				"has_installer":  true,
				"installer_path": `D:\Images\Install_macOS_Sequoia_15.8.3(24H241).dmg`,
			},
		},
		{
			DriverID:  driver.BuiltinReimsMacOSDriverID,
			Name:      "misnamed-dmg",
			State:     "running",
			Directory: t.TempDir(),
			DriverData: map[string]any{
				"has_installer":  true,
				"installer_path": `D:\Images\macOS-Sequoia-offline-installer.dmg`,
			},
		},
		{
			DriverID:   driver.BuiltinReimsMacOSDriverID,
			Name:       "no-installer",
			State:      "running",
			Directory:  t.TempDir(),
			DriverData: map[string]any{"has_installer": false},
		},
		{
			DriverID:  driver.BuiltinReimsMacOSDriverID,
			Name:      "official-offline",
			State:     "running",
			Directory: t.TempDir(),
			DriverData: map[string]any{
				"has_installer":  true,
				"installer_path": `D:\ReimsData\installers\macOS-Sequoia-15.8.4-24H326-offline-installer.img`,
			},
		},
	}
	if err := mgr.Registry().Register(plugin.PluginDef{
		Manifest: plugin.Manifest{Schema: 1, ID: "test.driver.macos", Version: "1.0.0", Name: plugin.LocalizedText{EnUS: "macOS"}},
		Source:   plugin.SourceBuiltin,
		Trust:    plugin.TrustOfficial,
		Desired:  true,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			sc.Registry().RegisterGuestDriver(sc, driver.BuiltinReimsMacOSDriverID, &stubMultiVMMacOSDriver{vms: vms})
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	mgr.Registry().Reconcile(t.Context())

	router := driver.NewRouter(mgr.Registry(), func() string { return dataRoot })
	a.driverRouter = router
	a.lifecycleSvc = vmlifecycle.New(mgr.Registry(), router, nil)

	// Providers declaring RequiresOfflineInstaller must reject local DMG, misnamed DMG, and missing installer.
	for _, vmName := range []string{"local-dmg", "misnamed-dmg", "no-installer"} {
		_, err := a.StartAutoInstall(AutoInstallStartRequest{
			PluginID:    "test.macos.offline",
			DriverID:    driver.BuiltinReimsMacOSDriverID,
			VMName:      vmName,
			Mode:        "recovery_only",
			SLAAccepted: true,
		})
		if err == nil || !strings.Contains(err.Error(), "offline installer") {
			t.Fatalf("StartAutoInstall(%s) = %v, want offline installer requirement error", vmName, err)
		}
		vmKey := vmKeyForDriver(driver.BuiltinReimsMacOSDriverID, vmName)
		if a.hasEphemeralVMAccess("test.macos.offline", vmKey) || a.hasActiveAgentSession(vmKey) {
			t.Fatalf("rejected StartAutoInstall(%s) must not grant access or start session", vmName)
		}
	}
	if len(startedVMs) != 0 {
		t.Fatalf("rejected VMs must not invoke autoinstall/start, got %v", startedVMs)
	}

	// Official offline-installer .img passes and starts normally.
	if _, err := a.StartAutoInstall(AutoInstallStartRequest{
		PluginID:    "test.macos.offline",
		DriverID:    driver.BuiltinReimsMacOSDriverID,
		VMName:      "official-offline",
		Mode:        "recovery_only",
		SLAAccepted: true,
	}); err != nil {
		t.Fatalf("StartAutoInstall(official-offline) failed: %v", err)
	}

	// Providers with RequiresOfflineInstaller=false are not blocked for local DMG media.
	if _, err := a.StartAutoInstall(AutoInstallStartRequest{
		PluginID:    "test.macos.any",
		DriverID:    driver.BuiltinReimsMacOSDriverID,
		VMName:      "local-dmg",
		Mode:        "recovery_only",
		SLAAccepted: true,
	}); err != nil {
		t.Fatalf("StartAutoInstall(RequiresOfflineInstaller=false) failed: %v", err)
	}
	if len(startedVMs) != 2 {
		t.Fatalf("expected 2 allowed autoinstall/start calls, got %v", startedVMs)
	}
}
