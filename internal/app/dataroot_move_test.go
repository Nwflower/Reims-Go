package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/i18n"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

func TestMigrateDataRootLogsPreflightFailure(t *testing.T) {
	base := t.TempDir()
	// A file in place of the settings directory prevents creating the location lock.
	blocker := filepath.Join(base, "settings")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(blocker, "location.json"))
	for _, key := range []string{"REIMS_GO_DATA_ROOT", "REIMS_CTL_CONFIG_DIR", "REIMS_CTL_DATA_DIR"} {
		t.Setenv(key, "")
	}
	target := folderTestDir(t, base, "new")
	a := &App{cfg: &config.Config{DataRoot: folderTestDir(t, base, "old"), Locale: i18n.ZhCN}}
	err := a.MigrateDataRoot(target)
	if err == nil || err.Error() != "无法开始迁移" {
		t.Fatalf("unexpected preflight message: %v", err)
	}
	if len(a.recentLogs) != 1 || !strings.Contains(a.recentLogs[0], "migration failed") || !strings.Contains(a.recentLogs[0], blocker) {
		t.Fatalf("missing migration error in activity log: %q", a.recentLogs)
	}
	if entries, err := os.ReadDir(target); err != nil || len(entries) != 0 {
		t.Fatalf("destination after preflight failure: %v, %v", entries, err)
	}
}

func TestMigrateDataRoot(t *testing.T) {
	for _, fail := range []bool{false, true} {
		name := "switch and clean"
		if fail {
			name = "failed switch and retry"
		}
		t.Run(name, func(t *testing.T) {
			base := t.TempDir()
			t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(base, "location.json"))
			t.Setenv("REIMS_GO_DATA_ROOT", "")
			t.Setenv("REIMS_CTL_CONFIG_DIR", "")
			t.Setenv("REIMS_CTL_DATA_DIR", "")
			source := folderTestDir(t, base, "old")
			target := folderTestDir(t, base, "new")
			cfg := &config.Config{DataRoot: source, Locale: i18n.ZhCN, FullscreenHotkey: "F9"}
			if err := cfg.EnsureDirs(); err != nil {
				t.Fatal(err)
			}
			if err := config.Save("", cfg); err != nil {
				t.Fatal(err)
			}
			if err := config.SaveLocation(source); err != nil {
				t.Fatal(err)
			}
			image := filepath.Join("images", "restore.img")
			for _, file := range []string{image, "personal.txt"} {
				if err := os.WriteFile(filepath.Join(source, file), []byte(file), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			a := newDisplayTestApp(t, &appSecondDriver{id: "test-driver"})
			a.cfg = cfg
			a.openDataRoot()
			policyDenied := errors.New("policy update failed")
			syncPolicy := func(context.Context, string, string) error {
				for _, boot := range []func(string, string) error{a.StartVM, a.ResumeVM} {
					var busy *i18n.CodedError
					if err := boot("", "test"); !errors.As(err, &busy) || busy.Code != "E_DATAROOT_MIGRATING" {
						t.Fatalf("boot during switch: %v", err)
					}
				}
				if !a.beforeClose(t.Context()) || a.ForceQuitApp() == nil {
					t.Fatal("quit during migration")
				}
				assertMoveFile(t, source, image)
				assertMoveFile(t, target, image)
				if fail {
					return policyDenied
				}
				return nil
			}
			if fail {
				var coded *i18n.CodedError
				if err := a.migrateDataRoot(target, syncPolicy); !errors.Is(err, policyDenied) || !errors.As(err, &coded) || coded.Code != "E_DATAROOT_MOVE" {
					t.Fatalf("switch error = %v", err)
				}
				root, ok := config.ReadLocation()
				if !ok || root != source || a.currentDataRoot() != source || a.migratingData {
					t.Fatalf("source not restored: pointer %q, app %q", root, a.currentDataRoot())
				}
				assertMoveFile(t, source, image)
				fail = false
			}
			if err := a.migrateDataRoot(target, syncPolicy); err != nil {
				t.Fatal(err)
			}
			resolved, setup, err := config.Resolve()
			if err != nil || setup || resolved.DataRoot != target || resolved.FullscreenHotkey != "F9" || a.currentDataRoot() != target || a.migratingData {
				t.Fatalf("after migration: cfg=%+v, setup=%t, app=%q, err=%v", resolved, setup, a.currentDataRoot(), err)
			}
			assertMoveFile(t, target, image)
			assertMoveFile(t, source, "personal.txt")
			if _, err := os.Stat(filepath.Join(source, image)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("old image: %v", err)
			}
		})
	}
}

func assertMoveFile(t *testing.T, root, filename string) {
	t.Helper()
	got, err := os.ReadFile(filepath.Join(root, filename))
	if err != nil || string(got) != filename {
		t.Fatalf("%s in %s: got %q, err=%v", filename, root, got, err)
	}
}

func TestMigrateDataRootRecoversInterruptedRuntimeReplacement(t *testing.T) {
	for _, published := range []bool{false, true} {
		name := "previous runtime moved to backup"
		if published {
			name = "replacement already published"
		}
		t.Run(name, func(t *testing.T) {
			base := t.TempDir()
			t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(base, "location.json"))
			for _, key := range []string{"REIMS_GO_DATA_ROOT", "REIMS_CTL_CONFIG_DIR", "REIMS_CTL_DATA_DIR"} {
				t.Setenv(key, "")
			}
			source := folderTestDir(t, base, "old")
			target := folderTestDir(t, base, "new")
			const id = "1234abc"
			cfg := &config.Config{DataRoot: source, ActiveRuntime: id}
			if err := cfg.EnsureDirs(); err != nil {
				t.Fatal(err)
			}
			if err := config.Save("", cfg); err != nil {
				t.Fatal(err)
			}
			if err := config.SaveLocation(source); err != nil {
				t.Fatal(err)
			}
			a := newDisplayTestApp(t, &appSecondDriver{id: "test-driver"})
			a.cfg = cfg
			a.openDataRoot()
			final := filepath.Join(cfg.RuntimesDir(), id)
			backup := final + ".replace.tmp"
			writeRuntime := func(dir, control string) {
				t.Helper()
				if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(`{"commit":"1234abc"}`), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "bin", "reims-ctl.exe"), []byte(control), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			writeRuntime(backup, "previous")
			want := "previous"
			if published {
				writeRuntime(final, "replacement")
				want = "replacement"
			}
			if err := a.MigrateDataRoot(target); err != nil {
				t.Fatal(err)
			}
			resolved, setup, err := config.Resolve()
			if err != nil || setup || resolved.ActiveRuntime != id || resolved.DataRoot != target || a.currentDataRoot() != target {
				t.Fatalf("config after migration = %+v, setup=%t, %v", resolved, setup, err)
			}
			active, err := rt.ResolveActive(resolved)
			if err != nil || active.Commit != id || active.Dir != filepath.Join(resolved.RuntimesDir(), id) {
				t.Fatalf("selected runtime after migration = %+v, %v", active, err)
			}
			if got, err := os.ReadFile(filepath.Join(active.Dir, "bin", "reims-ctl.exe")); err != nil || string(got) != want {
				t.Fatalf("moved runtime contents = %q, %v; want %q", got, err, want)
			}
			for _, gone := range []string{final, backup, active.Dir + ".replace.tmp", filepath.Join(source, "reims-go.json")} {
				if _, err := os.Lstat(gone); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("migration left %s: %v", gone, err)
				}
			}
		})
	}
}
