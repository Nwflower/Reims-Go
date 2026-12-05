package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/host"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

func TestDataRootSwitchCarriesASLRAndCleansSource(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(dir, "location.json"))
	old := config.Config{DataRoot: filepath.Join(dir, "old")}
	a := &App{cfg: &old}
	saved := old
	saved.QEMUASLR = true // The CLI enabled it after the desktop opened.
	saved.ActiveRuntime = "cli-selection"
	if err := config.Save("", &saved); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "new")
	calls := 0
	err := a.setDataRoot(target, func(_ context.Context, root, path string) error {
		calls++
		if root != old.RuntimesDir() || path != "" {
			t.Fatalf("unexpected policy update %q, %q", root, path)
		}
		// A preference save must finish while the Windows consent prompt is open.
		if _, err := a.SetFullscreenHotkey(FullscreenHotkeyConfig{Enabled: true, Hotkey: "F9"}); err != nil {
			return err
		}
		return a.SetMinimizeToTray(false)
	})
	if err != nil || calls != 1 {
		t.Fatalf("switch: calls=%d err=%v", calls, err)
	}
	stored, err := config.LoadExisting(filepath.Join(target, "reims-go.json"))
	if err != nil || !stored.QEMUASLR || stored.MinimizeToTray == nil || *stored.MinimizeToTray || a.cfg.DataRoot != target {
		t.Fatalf("new config: %+v, %v", stored, err)
	}
	if !stored.FullscreenHotkeyEnabled || stored.FullscreenHotkey != "F9" {
		t.Fatalf("new folder lost the fullscreen shortcut: %+v", stored)
	}
	source, err := config.LoadExisting(filepath.Join(old.DataRoot, "reims-go.json"))
	if err != nil || !source.QEMUASLR || source.ActiveRuntime != saved.ActiveRuntime {
		t.Fatalf("shortcut save replaced the CLI selection: %+v, %v", source, err)
	}
	if err := a.setDataRoot(target, func(context.Context, string, string) error {
		t.Fatal("same directory must retain its rule")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestDataRootSwitchUsesDestinationPolicy(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		dir := t.TempDir()
		t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(dir, "location.json"))
		old := config.Config{DataRoot: filepath.Join(dir, "old"), QEMUASLR: !enabled}
		next := config.Config{DataRoot: filepath.Join(dir, "next"), QEMUASLR: enabled, ActiveRuntime: "new"}
		if err := config.Save("", &next); err != nil {
			t.Fatal(err)
		}
		runtimeDir := folderTestDir(t, next.RuntimesDir(), "new")
		if err := os.WriteFile(filepath.Join(runtimeDir, "manifest.json"), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		a := &App{cfg: &old}
		var updates [][2]string
		err := a.setDataRoot(next.DataRoot, func(_ context.Context, root, path string) error {
			updates = append(updates, [2]string{root, path})
			return nil
		})
		want := [][2]string{{old.RuntimesDir(), ""}}
		if enabled {
			runtime := rt.Installed{Dir: runtimeDir}
			want = append(want, [2]string{next.RuntimesDir(), runtime.QemuPath()})
		}
		if err != nil || a.cfg.QEMUASLR != enabled || !reflect.DeepEqual(updates, want) {
			t.Fatalf("destination enabled=%v: cfg=%+v updates=%v err=%v", enabled, a.cfg, updates, err)
		}
	}
}

func TestDataRootSwitchRestoresSourceOnPublishFailure(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(dir, "location.json"))
	old := config.Config{DataRoot: filepath.Join(dir, "old"), QEMUASLR: true, ActiveRuntime: "old"}
	if err := config.SaveLocation(old.DataRoot); err != nil {
		t.Fatal(err)
	}
	runtimeDir := folderTestDir(t, old.RuntimesDir(), "old")
	if err := os.WriteFile(filepath.Join(runtimeDir, "manifest.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	next := filepath.Join(dir, "next")
	a := &App{cfg: &old}
	var paths []string
	err := a.setDataRoot(next, func(_ context.Context, root, path string) error {
		if root != old.RuntimesDir() {
			return errors.New("unexpected registry root")
		}
		paths = append(paths, path)
		if path == "" {
			// The destination can no longer accept the config after the source rule was cleared.
			folderTestDir(t, next, "reims-go.json")
		}
		return nil
	})
	runtime := rt.Installed{Dir: runtimeDir}
	location, ok := config.ReadLocation()
	if err == nil || a.cfg.DataRoot != old.DataRoot || !ok || location != old.DataRoot || !reflect.DeepEqual(paths, []string{"", runtime.QemuPath()}) {
		t.Fatalf("failed switch: cfg=%+v, location=%s, updates=%v err=%v", a.cfg, location, paths, err)
	}
}

func TestDataRootSwitchRollsBackPartialPolicyWrites(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(dir, "location.json"))
	old := config.Config{DataRoot: filepath.Join(dir, "old"), QEMUASLR: true, ActiveRuntime: "installed"}
	next := config.Config{DataRoot: filepath.Join(dir, "next")}
	if err := config.SaveLocation(old.DataRoot); err != nil {
		t.Fatal(err)
	}
	for _, cfg := range []config.Config{old, next} {
		dir := folderTestDir(t, cfg.RuntimesDir(), "installed")
		if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	oldRuntime := rt.Installed{Dir: filepath.Join(old.RuntimesDir(), "installed")}
	nextRuntime := rt.Installed{Dir: filepath.Join(next.RuntimesDir(), "installed")}
	clearOld := [2]string{old.RuntimesDir(), ""}
	restoreOld := [2]string{old.RuntimesDir(), oldRuntime.QemuPath()}
	enableNext := [2]string{next.RuntimesDir(), nextRuntime.QemuPath()}
	clearNext := [2]string{next.RuntimesDir(), ""}
	partial := errors.New("incomplete registry write")
	for _, tc := range []struct {
		name   string
		failAt [2]string
		err    error
		want   [][2]string
	}{
		{"source", clearOld, partial, [][2]string{clearOld, restoreOld}},
		{"target", enableNext, partial, [][2]string{clearOld, enableNext, clearNext, restoreOld}},
		{"declined", clearOld, host.ErrElevationDeclined, [][2]string{clearOld}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var updates [][2]string
			a := &App{cfg: &old}
			err := a.setDataRoot(next.DataRoot, func(_ context.Context, root, path string) error {
				operation := [2]string{root, path}
				updates = append(updates, operation)
				if operation == tc.failAt {
					return tc.err
				}
				return nil
			})
			location, ok := config.ReadLocation()
			if !errors.Is(err, tc.err) || !reflect.DeepEqual(updates, tc.want) || a.cfg.DataRoot != old.DataRoot || !ok || location != old.DataRoot {
				t.Fatalf("updates=%v, location=%q, cfg=%+v, err=%v", updates, location, a.cfg, err)
			}
		})
	}
}
