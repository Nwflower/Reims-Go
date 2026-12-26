package app

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/Nwflower/reims-go/internal/control"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/plugin"
)

func TestPhysicalDiskKeepsInstallerDownload(t *testing.T) {
	opts := reims.CreateOpts{SourceMode: "offline", MacOS: "tahoe", Disk: `\\.\PhysicalDrive3`, DiskMode: "in-place"}
	if kind, version := createInstallerTarget(opts); kind != "offline" || version != "tahoe" {
		t.Fatalf("offline target %q %q", kind, version)
	}
	opts.SourceMode = "apple"
	if kind, _ := createInstallerTarget(opts); kind != "online" {
		t.Fatalf("online target %q", kind)
	}
	opts.SourceMode = "disk"
	if kind, _ := createInstallerTarget(opts); kind != "" {
		t.Fatalf("import would download %q", kind)
	}
}

func TestPhysicalSystemDiskBlocksAutoInstallBeforeSideEffects(t *testing.T) {
	vm := driver.VMInfo{
		DriverID: driver.BuiltinReimsMacOSDriverID, Name: "physical", State: "running",
		Phase: driver.PhaseRecovery, DiskPath: `\\.\PhysicalDrive4`, Directory: t.TempDir(),
		DriverData: map[string]any{"has_installer": true, "installer_path": "offline.img", "recovery_mode": true},
	}
	a, mgr, dataRoot := newHardeningTestApp(t, vm)
	const pluginID = "test.physical.auto"
	const secret = "password"
	perms := []string{"vm:read", "vm:screen", "qmp:write", "vm:control"}
	var calls atomic.Int32
	ep := &stubInProcessAutoInstallEndpoint{onCall: func(method string, _ any) (any, error) {
		calls.Add(1)
		return map[string]any{"status": "running"}, nil
	}}
	if err := mgr.Registry().Register(plugin.PluginDef{
		Manifest: plugin.Manifest{
			Schema: 1, ID: pluginID, Name: plugin.LocalizedText{EnUS: "Auto"}, Version: "1.0.0", Permissions: perms,
			Settings: &plugin.SettingsSchema{Properties: map[string]plugin.SettingProperty{secret: {Type: "string", Secret: true}}},
			Contributes: plugin.Contributes{AutoInstallers: []plugin.AutoInstallerContribution{{
				ID: "auto", GuestFamilies: []string{"macos"}, RequiresOfflineInstaller: true, SecretSetting: secret,
			}}},
		},
		Source: plugin.SourceBuiltin, Trust: plugin.TrustOfficial, Desired: true, ApprovedPermissions: perms,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			sc.Registry().RegisterInProcessEndpoint(sc, ep)
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	mgr.Registry().Reconcile(t.Context())
	t.Cleanup(func() { a.closeAgentSessions(true) })
	a.confirm.emit = func(p ConfirmPrompt) {
		t.Error("raw system disk requested authorization")
		go func() { _ = a.ResolveConfirmRequest(p.ID, false, 0, false) }()
	}
	assertBlocked := func(err error) {
		t.Helper()
		var coded *i18n.CodedError
		if !errors.As(err, &coded) || coded.Code != "E_AUTOINSTALL_RAW_DISK" {
			t.Fatalf("expected raw disk rejection, got %v", err)
		}
	}
	_, err := a.PreflightAutoInstall(pluginID, vm.DriverID, vm.Name, "")
	assertBlocked(err)
	for _, id := range []string{vm.DriverID, ""} {
		_, err = a.StartAutoInstall(AutoInstallStartRequest{
			PluginID: pluginID, VMName: vm.Name, DriverID: id, Mode: "recovery_only", SLAAccepted: true,
		})
		assertBlocked(err)
		_, err = a.StartAutoInstall(AutoInstallStartRequest{
			PluginID: pluginID, VMName: vm.Name, DriverID: id, Mode: "full", SLAAccepted: true,
			FullName: "Test Account", AccountName: "test", Password: "test-password", SaveUnlockCredential: true,
		})
		assertBlocked(err)
		_, err = a.ResumeAutoInstall(pluginID, id, vm.Name)
		assertBlocked(err)
	}
	raw, err := json.Marshal(control.AutoInstallRequest{
		Action: "resume", DataRoot: dataRoot, PluginID: pluginID, DriverID: vm.DriverID, VMName: vm.Name,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.handleControlAutoInstall(t.Context(), raw)
	assertBlocked(err)
	key := vm.Ref().Key()
	// An auto-installer that already has VM access must still pass the target
	// check before its session.begin can request protected-phase authorization.
	a.grantEphemeralVMAccess(pluginID, key)
	raw, err = json.Marshal(map[string]any{"vm": key, "request_protected_phase_auth": true})
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.handleSessionBegin(t.Context(), raw, mgr, pluginID)
	a.revokeEphemeralVMAccessGuarded(pluginID, key, 0, nil)
	assertBlocked(err)
	if got := calls.Load(); got != 0 {
		t.Fatalf("auto-installer received %d calls", got)
	}
	if a.hasEphemeralVMAccess(pluginID, key) || a.hasActiveAgentSession(key) {
		t.Fatal("raw system disk granted VM access or started a session")
	}
	if _, ok := a.lookupProtectedPhaseGrant(pluginID, key); ok {
		t.Fatal("raw system disk was granted protected-phase access")
	}
	if _, err := mgr.SecretSetting(pluginID, key, secret); !errors.Is(err, plugin.ErrSecretEmpty) {
		t.Fatalf("expected empty credential, got %v", err)
	}
	if _, err := a.ResumeAutoInstall(pluginID, vm.DriverID, "unresolved"); err == nil {
		t.Fatal("resumed installation for an unresolved VM")
	}
	a.beginAgentSession(mgr, pluginID, vm, "Auto", "stage3_install_wait", "lock", true)
	a.setAgentSessionAutoInstallConfig(key, pluginID, "recovery_only", "", false)
	if err := a.PauseAgentSession(vm.DriverID, vm.Name); err != nil {
		t.Fatal(err)
	}
	assertBlocked(a.ResumeAgentSession(vm.DriverID, vm.Name))
	a.sessions.mu.Lock()
	stillPaused := a.sessions.active[key] != nil && a.sessions.active[key].hostPaused
	a.sessions.mu.Unlock()
	if !stillPaused {
		t.Fatal("rejected resume cleared the existing pause")
	}
}
