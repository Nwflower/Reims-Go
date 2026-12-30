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
			got := withActiveRuntime(host.Report{Capabilities: host.Capabilities{WindowsRuntime: true}}, cfg, dataroot.Status{})
			if !reflect.DeepEqual(got.Runtimes, list) || !reflect.DeepEqual(got.ActiveRuntime, want) {
				t.Fatalf("inventory mismatch with %s selected after installing %s", selection, version)
			}
			wantRunner := host.Ready
			if want == nil {
				if err == nil || errors.Is(err, rt.ErrNoActiveRuntime) {
					wantRunner = host.NotReady
				} else {
					wantRunner = host.Failed
				}
			}
			if got.Host.Capabilities.Runner != wantRunner {
				t.Fatalf("selection %q runner=%v want=%v (err=%v)", selection, got.Host.Capabilities.Runner, wantRunner, err)
			}
		}
	}
}
