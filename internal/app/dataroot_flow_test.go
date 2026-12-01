package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/datamigrate"
	"github.com/Nwflower/reims-go/internal/dataroot"
	"github.com/Nwflower/reims-go/internal/version"
)

func dirEntries(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	_ = filepath.Walk(dir, func(p string, _ os.FileInfo, err error) error {
		if err == nil && p != dir {
			out = append(out, p)
		}
		return nil
	})
	return out
}

// Before first-run setup a.cfg only suggests a folder. Picking a language on
// the setup screen or starting plugins must not write anything into it.
func TestNothingWrittenBeforeSetup(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.DataRoot = dir
	a := &App{cfg: cfg, needsSetup: true}

	if err := a.SetLocale("en-US"); err != nil {
		t.Fatalf("SetLocale before setup: %v", err)
	}
	if a.cfg.Locale != "en-US" {
		t.Fatalf("locale not kept in memory: %q", a.cfg.Locale)
	}
	a.initPlugins()
	if a.pluginMgr != nil {
		t.Fatal("plugins started before setup")
	}
	a.appendUICrashLog("renderer unresponsive")
	if got := dirEntries(t, dir); len(got) != 0 {
		t.Fatalf("suggested folder written before setup: %v", got)
	}
	if err := a.StartVM("mac"); err == nil {
		t.Fatal("StartVM before setup must be refused")
	}
}

// A folder written by a newer release opens read-only: settings, VM starts
// and plugins are all refused, and the folder is left as it was.
func TestReadOnlyFolderRefusesWrites(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "reims-go.json")
	if err := os.WriteFile(cfgPath, []byte(`{"data_root": "x", "locale": "zh-CN"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, datamigrate.StampFile), []byte(`{"data_version": 999}`), 0o644); err != nil {
		t.Fatal(err)
	}
	before := dirEntries(t, dir)

	cfg := config.Default()
	cfg.DataRoot = dir
	a := &App{cfg: cfg, root: dataroot.Open(dir, version.Version)}
	if !a.root.ReadOnly {
		t.Fatalf("root = %+v, want read-only", a.root)
	}

	if err := a.SetLocale("en-US"); err == nil {
		t.Fatal("SetLocale on a read-only folder must fail")
	}
	if raw, _ := os.ReadFile(cfgPath); string(raw) != `{"data_root": "x", "locale": "zh-CN"}` {
		t.Fatalf("config rewritten: %s", raw)
	}
	if err := a.StartVM("mac"); err == nil {
		t.Fatal("StartVM on a read-only folder must be refused")
	}
	a.initPlugins()
	if a.pluginMgr != nil {
		t.Fatal("plugins started on a read-only folder")
	}
	a.appendUICrashLog("renderer unresponsive")
	if got := dirEntries(t, dir); len(got) != len(before) {
		t.Fatalf("read-only folder changed: before %v, after %v", before, got)
	}
}
