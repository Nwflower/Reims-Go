package plugin_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/plugin"
)

func TestStateStorePersistsSettingsAcrossReopen(t *testing.T) {
	dir := t.TempDir()
	store := plugin.NewStateStore(dir)
	state, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	const id = "test.settings"
	state.Plugins[id] = &plugin.PluginRecord{ID: id, Enabled: true, AppSettings: map[string]any{"enabled": true}}
	if err := store.Save(state); err != nil {
		t.Fatal(err)
	}
	state.Plugins[id].Enabled = false
	if err := store.Save(state); err != nil {
		t.Fatal(err)
	}
	state, err = plugin.NewStateStore(dir).Load()
	if err != nil {
		t.Fatal(err)
	}
	if rec := state.Plugins[id]; rec == nil || rec.Enabled || rec.AppSettings["enabled"] != true {
		t.Fatalf("reopened plugin = %+v", rec)
	}
	backup, err := os.ReadFile(store.Path() + ".bak")
	if err != nil {
		t.Fatal(err)
	}
	restoreDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(restoreDir, plugin.StateFileName), backup, 0o600); err != nil {
		t.Fatal(err)
	}
	previous, err := plugin.NewStateStore(restoreDir).Load()
	if err != nil {
		t.Fatal(err)
	}
	if rec := previous.Plugins[id]; rec == nil || !rec.Enabled {
		t.Fatalf("backup plugin = %+v", rec)
	}
}

func TestStateStoreReportsCorruption(t *testing.T) {
	store := plugin.NewStateStore(t.TempDir())
	if err := os.WriteFile(store.Path(), []byte(`{"plugins":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if state, err := store.Load(); err == nil || state != nil {
		t.Fatalf("corrupt JSON loaded as %+v, error: %v", state, err)
	}
}

func TestLegacyPluginChoicesSurviveSave(t *testing.T) {
	store := plugin.NewStateStore(t.TempDir())
	legacy := `{"schema":1,"plugins":{
		"test.on":{"id":"test.on","enabled":true,"pinned":true,"approved_entry_hash":"abc"},
		"test.off":{"id":"test.off","enabled":false,"blocking_guard_ok":true,"app_settings":{"key":"value"}}
	}}`
	if err := os.WriteFile(store.Path(), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	state, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Save(state); err != nil {
		t.Fatal(err)
	}
	saved, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if on := saved.Plugins["test.on"]; on == nil || !on.Enabled || on.ApprovedEntryHash != "abc" {
		t.Fatalf("lost enabled plugin or approval: %+v", on)
	}
	if off := saved.Plugins["test.off"]; off == nil || off.Enabled || off.AppSettings["key"] != "value" {
		t.Fatalf("lost disabled plugin or settings: %+v", off)
	}
}
