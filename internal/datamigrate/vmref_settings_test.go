package datamigrate

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/plugin"
)

func TestV3MigratesVMSettingsToVMRefKeys(t *testing.T) {
	root := t.TempDir()
	key := driver.NewVMRef(driver.BuiltinReimsMacOSDriverID, "mac").Key()
	store := plugin.NewStateStore(plugin.NewPluginsLayout(root).Root)
	if err := store.Save(&plugin.StateFile{Plugins: map[string]*plugin.PluginRecord{
		"test.plugin": {ID: "test.plugin", VMSettings: map[string]map[string]any{
			"mac": {"legacy": true, "priority": "old"},
			key:   {"priority": "new"},
		}},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := writeStamp(root, Stamp{DataVersion: 2}); err != nil {
		t.Fatal(err)
	}
	res, err := Run(root, "dev")
	if err != nil || res.From != 2 || res.To != CurrentVersion {
		t.Fatalf("Run = %+v, %v", res, err)
	}
	st, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	vals := st.Plugins["test.plugin"].VMSettings[key]
	if vals["legacy"] != true || vals["priority"] != "new" {
		t.Fatalf("merged settings = %+v", vals)
	}
	if _, ok := st.Plugins["test.plugin"].VMSettings["mac"]; ok {
		t.Fatal("legacy key remains")
	}
	path := store.Path()
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Run(root, "dev"); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("idempotent migration rewrote state.json")
	}
	if _, err := os.Stat(filepath.Join(root, StampFile)); err != nil {
		t.Fatal(err)
	}
}
