package guest

import (
	"context"
	"os"
	"slices"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/macos/installguide"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
)

func testCallbacks(t *testing.T, settings map[string]any) builtin.HostCallbacks {
	t.Helper()
	root := t.TempDir()
	return builtin.HostCallbacks{
		GetConfig: func() config.Config { return config.Config{DataRoot: root} },
		GetSetting: func(pluginID, _ string, key string) (any, bool) {
			if pluginID != ID {
				return nil, false
			}
			v, ok := settings[key]
			return v, ok
		},
	}
}

func TestGuestPluginOwnsStaticDriverAndInstallGuide(t *testing.T) {
	reg := plugin.NewRegistry(nil)
	if err := Register(reg, testCallbacks(t, nil), nil); err != nil {
		t.Fatal(err)
	}
	reg.Reconcile(context.Background())
	if !reg.IsActive(ID) {
		t.Fatal("guest plugin should default to active")
	}
	info, _ := reg.Info(ID)
	if info.System || !info.Enabled {
		t.Fatalf("guest plugin must be optional and enabled: %+v", info)
	}
	if !slices.Contains(reg.DeclaredDriverIDs(ID), IDDriver) {
		t.Fatal("driver is not statically declared")
	}
	if _, ok := reg.GuestDriver(IDDriver); !ok {
		t.Fatal("driver ID changed or was not registered")
	}
	router := driver.NewRouter(reg, nil)
	if drv, err := router.DriverByID(IDDriver); err != nil || drv.ID() != IDDriver {
		t.Fatalf("registered driver does not satisfy driver.Driver: %v, %v", drv, err)
	}
	if reg.Hooks().HasSubscribers(plugin.EventVMBeforeStart) {
		t.Fatal("macOS disk preparation must not run in vm.beforeStart")
	}
	if _, ok := reg.LookupService(ServiceInstallGuide); !ok {
		t.Fatal("install guide service missing")
	}
	if err := reg.SetDesired(context.Background(), ID, false); err != nil {
		t.Fatal(err)
	}
	if reg.IsActive(ID) {
		t.Fatal("optional guest plugin did not disable")
	}
	if _, ok := reg.GuestDriver(IDDriver); ok {
		t.Fatal("driver remained after guest plugin disable")
	}
}

func TestMigrateFilesPreservesChoicesBeforeRegistration(t *testing.T) {
	root := t.TempDir()
	store := plugin.NewStateStore(plugin.NewPluginsLayout(root).Root)
	if err := store.Save(&plugin.StateFile{Plugins: map[string]*plugin.PluginRecord{
		builtin.IDCore:                 {ID: builtin.IDCore, Enabled: true, AppSettings: map[string]any{SettingWHPXFallback: false, SettingWin10ColdReboot: false}},
		"builtin.compat.whpx-fallback": {ID: "builtin.compat.whpx-fallback", Enabled: false},
		LegacyInstallGuideID:           {ID: LegacyInstallGuideID, Enabled: false},
		builtin.IDClipboard:            {ID: builtin.IDClipboard, Enabled: false},
	}}); err != nil {
		t.Fatal(err)
	}
	if SettingOnInState(plugin.ReadState(root), SettingWHPXFallback) {
		t.Fatal("old off switch not honoured")
	}
	if err := MigrateFiles(root); err != nil {
		t.Fatal(err)
	}
	statePath := store.Path()
	first, _ := os.ReadFile(statePath)
	if err := MigrateFiles(root); err != nil {
		t.Fatal(err)
	}
	second, _ := os.ReadFile(statePath)
	if string(first) != string(second) {
		t.Fatal("second migration rewrote state")
	}
	st := plugin.ReadState(root)
	rec := st.Plugins[ID]
	if rec == nil || !rec.Enabled {
		t.Fatalf("guest record = %+v", rec)
	}
	if SettingOn(rec.AppSettings, SettingWHPXFallback) || SettingOn(rec.AppSettings, SettingWin10ColdReboot) || SettingOn(rec.AppSettings, SettingInstallGuide) {
		t.Fatalf("choices lost: %+v", rec.AppSettings)
	}
	if hasKey(st.Plugins[builtin.IDCore].AppSettings, SettingWHPXFallback) {
		t.Fatal("old core setting left behind")
	}
	if st.Plugins[builtin.IDClipboard] == nil || st.Plugins[builtin.IDClipboard].Enabled {
		t.Fatal("unrelated plugin changed")
	}
	if st.Plugins["builtin.compat.whpx-fallback"] == nil {
		t.Fatal("unreleased compat record should be left untouched")
	}
	for _, id := range retiredIDs {
		if _, ok := st.Plugins[id]; ok {
			t.Errorf("retired %s remains", id)
		}
	}
	mgr, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: root, HostVersion: "0.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	if err := Register(mgr.Registry(), testCallbacks(t, rec.AppSettings), mgr.DesiredFor); err != nil {
		t.Fatal(err)
	}
	mgr.Registry().Reconcile(context.Background())
	if _, ok := mgr.Registry().LookupService(ServiceInstallGuide); ok {
		t.Fatal("disabled install guide was activated")
	}
}

func TestNewExplicitSettingsWinOverLegacy(t *testing.T) {
	st := &plugin.StateFile{Plugins: map[string]*plugin.PluginRecord{
		ID:                             {ID: ID, Enabled: true, AppSettings: map[string]any{SettingWHPXFallback: true, SettingInstallGuide: true}},
		builtin.IDCore:                 {ID: builtin.IDCore, AppSettings: map[string]any{SettingWHPXFallback: false}},
		"builtin.compat.whpx-fallback": {ID: "builtin.compat.whpx-fallback", Enabled: false},
		LegacyInstallGuideID:           {ID: LegacyInstallGuideID, Enabled: false},
	}}
	if !MigrateState(st) {
		t.Fatal("expected migration")
	}
	if !SettingOn(st.Plugins[ID].AppSettings, SettingWHPXFallback) || !SettingOn(st.Plugins[ID].AppSettings, SettingInstallGuide) {
		t.Fatalf("legacy values overwrote explicit ones: %+v", st.Plugins[ID].AppSettings)
	}
}

func TestMigrateLedgerMovesOnlyMacOSCoreKeys(t *testing.T) {
	ledger := &plugin.ArgLedger{Version: 1, Owners: map[string][]plugin.ArgFragment{
		builtin.IDCore:                {{PluginID: builtin.IDCore, Key: keyKernelIrqchip}, {PluginID: builtin.IDCore, Key: "host-other"}},
		"builtin.prep.offline-helper": {{PluginID: "builtin.prep.offline-helper", Key: keyOfflineHelper}},
	}}
	if !MigrateLedger(ledger) {
		t.Fatal("expected ledger migration")
	}
	if len(ledger.Owners[ID]) != 1 || len(ledger.Owners[builtin.IDCore]) != 1 || len(ledger.Owners["builtin.prep.offline-helper"]) != 1 {
		t.Fatalf("owners = %+v", ledger.Owners)
	}
	if MigrateLedger(ledger) {
		t.Fatal("second ledger migration changed data")
	}
}

func TestInstallGuideSettingAndPluginLifecycle(t *testing.T) {
	reg := plugin.NewRegistry(nil)
	cb := testCallbacks(t, nil)
	if err := Register(reg, cb, nil); err != nil {
		t.Fatal(err)
	}
	reg.Reconcile(context.Background())
	raw, ok := reg.LookupService(ServiceInstallGuide)
	if !ok {
		t.Fatal("guide service missing")
	}
	mgr := raw.(*installguide.Manager)
	if err := reg.SetDesired(context.Background(), ID, false); err != nil {
		t.Fatal(err)
	}
	if mgr.Start(context.Background(), installguide.Guide{Name: "mac", PID: 1}) {
		t.Fatal("closed guide accepted work")
	}
	offReg := plugin.NewRegistry(nil)
	if err := Register(offReg, testCallbacks(t, map[string]any{SettingInstallGuide: false}), nil); err != nil {
		t.Fatal(err)
	}
	offReg.Reconcile(context.Background())
	if _, ok := offReg.LookupService(ServiceInstallGuide); ok {
		t.Fatal("setting off still provided guide")
	}
}

func TestBuiltinMacOSImagesPluginLifecycle(t *testing.T) {
	reg := plugin.NewRegistry(nil)
	if err := Register(reg, testCallbacks(t, nil), nil); err != nil {
		t.Fatal(err)
	}
	reg.Reconcile(context.Background())
	if !reg.IsActive(IDImages) {
		t.Fatal("macOS images plugin should default to active")
	}
	sources := reg.ImageSources()
	if len(sources) != 1 || sources[0].PluginID != IDImages || sources[0].Native != NativeImageSourceMacOS {
		t.Fatalf("unexpected image sources: %+v", sources)
	}
	if err := reg.SetDesired(context.Background(), IDImages, false); err != nil {
		t.Fatal(err)
	}
	if reg.IsActive(IDImages) {
		t.Fatal("macOS images plugin did not disable")
	}
	if got := reg.ImageSources(); len(got) != 0 {
		t.Fatalf("expected zero image sources after disable, got %+v", got)
	}
	if err := reg.SetDesired(context.Background(), IDImages, true); err != nil {
		t.Fatal(err)
	}
	if got := reg.ImageSources(); len(got) != 1 || got[0].ID != NativeImageSourceMacOS {
		t.Fatalf("expected macOS image source restored after re-enable, got %+v", got)
	}
}

func TestBuiltinMacOSAutoInstallPluginLifecycleAndDependencyCascade(t *testing.T) {
	reg := plugin.NewRegistry(nil)
	cb := testCallbacks(t, nil)
	cb.PluginDataDir = func(string) string { return t.TempDir() }
	if err := builtin.RegisterAll(reg, cb, nil); err != nil {
		t.Fatal(err)
	}
	if err := Register(reg, cb, nil); err != nil {
		t.Fatal(err)
	}
	reg.Reconcile(context.Background())

	info, ok := reg.Info(IDAutoInstall)
	if !ok {
		t.Fatalf("missing %s in registry", IDAutoInstall)
	}
	if info.Source != plugin.SourceBuiltin || info.Trust != plugin.TrustOfficial || info.System || info.Removable {
		t.Fatalf("unexpected builtin metadata: %+v", info)
	}
	if !info.Enabled || info.State != plugin.StateActive {
		t.Fatalf("expected builtin auto-install active by default, got enabled=%v state=%s", info.Enabled, info.State)
	}
	providers := reg.AutoInstallersForFamily("macos")
	if len(providers) != 1 || providers[0].PluginID != IDAutoInstall || providers[0].ID != AutoInstallerIDMacOSLocal {
		t.Fatalf("unexpected macOS auto-installers: %+v", providers)
	}
	if reg.InProcessEndpoint(IDAutoInstall) == nil {
		t.Fatal("expected active in-process endpoint for builtin auto-install")
	}

	// Disabling leaves zero residue.
	if err := reg.SetDesired(context.Background(), IDAutoInstall, false); err != nil {
		t.Fatal(err)
	}
	if reg.IsActive(IDAutoInstall) {
		t.Fatal("builtin auto-install should be inactive after disable")
	}
	if got := reg.AutoInstallersForFamily("macos"); len(got) != 0 {
		t.Fatalf("expected zero auto-installers after disable, got %+v", got)
	}
	if reg.InProcessEndpoint(IDAutoInstall) != nil {
		t.Fatal("in-process endpoint remained after disable")
	}

	// Re-enabling restores contribution & endpoint.
	if err := reg.SetDesired(context.Background(), IDAutoInstall, true); err != nil {
		t.Fatal(err)
	}
	if !reg.IsActive(IDAutoInstall) || reg.InProcessEndpoint(IDAutoInstall) == nil {
		t.Fatal("builtin auto-install did not reactivate cleanly")
	}

	// Disabling builtin.computer-use cascades builtin.macos.autoinstall to pending.
	if err := reg.SetDesired(context.Background(), builtin.IDComputerUse, false); err != nil {
		t.Fatal(err)
	}
	if reg.StateOf(IDAutoInstall) != plugin.StatePending {
		t.Fatalf("expected state=pending when computer-use is disabled, got %s", reg.StateOf(IDAutoInstall))
	}
	if got := reg.AutoInstallersForFamily("macos"); len(got) != 0 {
		t.Fatalf("expected zero auto-installers while computer-use is off, got %+v", got)
	}

	// Re-enabling builtin.computer-use automatically reactivates builtin.macos.autoinstall.
	if err := reg.SetDesired(context.Background(), builtin.IDComputerUse, true); err != nil {
		t.Fatal(err)
	}
	if !reg.IsActive(IDAutoInstall) || len(reg.AutoInstallersForFamily("macos")) != 1 {
		t.Fatalf("expected builtin auto-install to auto-recover when computer-use returns, state=%s", reg.StateOf(IDAutoInstall))
	}
}
