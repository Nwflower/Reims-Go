package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/i18n"
)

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
				if err := a.migrateDataRoot(target, syncPolicy); !errors.Is(err, policyDenied) {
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
