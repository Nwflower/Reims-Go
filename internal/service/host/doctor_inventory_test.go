package host

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/dataroot"
	"github.com/Nwflower/reims-go/internal/host"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

func TestDoctorInventoryMatchesRuntimeResolver(t *testing.T) {
	cfg := &config.Config{DataRoot: t.TempDir()}
	for _, version := range []string{"current", "backup", "2df30ff"} {
		dir := filepath.Join(cfg.RuntimesDir(), version)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
		for _, selection := range []string{"", "current", "missing", rt.DefaultKind + "/backup", "abcdef0-wire2", "2df30ff"} {
			cfg.ActiveRuntime = selection
			want, err := rt.ResolveActive(cfg)
			list, listErr := rt.List(cfg)
			if listErr != nil {
				t.Fatal(listErr)
			}
			got := withActiveRuntime(host.Report{}, cfg, dataroot.Status{})
			if !reflect.DeepEqual(got.Runtimes, list) || !reflect.DeepEqual(got.ActiveRuntime, want) {
				t.Fatalf("inventory mismatch with %s selected after installing %s", selection, version)
			}
			_, resolveErr := activeFromInventory(cfg, list)
			if (err == nil) != (resolveErr == nil) || errors.Is(err, rt.ErrNoActiveRuntime) != errors.Is(resolveErr, rt.ErrNoActiveRuntime) {
				t.Fatalf("selection %q errors %v and %v", selection, err, resolveErr)
			}
		}
	}
}
