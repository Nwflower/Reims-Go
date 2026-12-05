package datamigrate

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/macos/guest"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
)

func TestV1ToV3GuestPluginMigration(t *testing.T) {
	root := t.TempDir()
	vmDir := mkVM(t, root, "mac", map[string]string{"vm.toml": "name = 'mac'"})
	ledger := &plugin.ArgLedger{Version: 1, Owners: map[string][]plugin.ArgFragment{
		builtin.IDCore: {
			{PluginID: builtin.IDCore, Key: "kernel-irqchip", Tokens: []string{"-machine", "kernel-irqchip=off"}},
			{PluginID: builtin.IDCore, Key: "host-owned", Tokens: []string{"-rtc", "base=utc"}},
		},
	}}
	if err := plugin.SaveArgLedger(vmDir, ledger); err != nil {
		t.Fatal(err)
	}
	store := plugin.NewStateStore(plugin.NewPluginsLayout(root).Root)
	if err := store.Save(&plugin.StateFile{Plugins: map[string]*plugin.PluginRecord{
		builtin.IDCore:             {ID: builtin.IDCore, Enabled: true, AppSettings: map[string]any{guest.SettingWHPXFallback: false}},
		guest.LegacyInstallGuideID: {ID: guest.LegacyInstallGuideID, Enabled: false},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, StampFile), []byte(`{"data_version":1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(store.Path())
	if err != nil {
		t.Fatal(err)
	}
	res, err := Run(root, "0.2.12")
	if err != nil {
		t.Fatal(err)
	}
	if res.From != 1 || res.To != CurrentVersion {
		t.Fatalf("result = %+v", res)
	}
	backup, err := os.ReadFile(store.Path() + ".bak")
	if err != nil || string(backup) != string(original) {
		t.Fatalf("v1 original backup changed: %v", err)
	}
	if got := marker(t, vmDir); got != driver.BuiltinReimsMacOSDriverID {
		t.Fatalf("late v1 VM marker = %q", got)
	}
	st, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	rec := st.Plugins[guest.ID]
	if rec == nil || !rec.Enabled {
		t.Fatalf("guest record = %+v", rec)
	}
	if guest.SettingOn(rec.AppSettings, guest.SettingWHPXFallback) || guest.SettingOn(rec.AppSettings, guest.SettingInstallGuide) {
		t.Fatalf("settings = %+v", rec.AppSettings)
	}
	if _, ok := st.Plugins[guest.LegacyInstallGuideID]; ok {
		t.Fatal("old install-guide record remains")
	}
	got, err := plugin.LoadArgLedger(vmDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Owners[guest.ID]) != 1 || got.Owners[guest.ID][0].Key != "kernel-irqchip" {
		t.Fatalf("guest ledger = %+v", got.Owners)
	}
	if len(got.Owners[builtin.IDCore]) != 1 || got.Owners[builtin.IDCore][0].Key != "host-owned" {
		t.Fatalf("unrelated ledger moved: %+v", got.Owners)
	}
	if _, err := os.Stat(filepath.Join(vmDir, plugin.ArgLedgerFileName+".bak")); err != nil {
		t.Fatalf("ledger backup: %v", err)
	}
	res, err = Run(root, "0.2.12")
	if err != nil || len(res.Applied) != 0 {
		t.Fatalf("second run = %+v, %v", res, err)
	}
}
