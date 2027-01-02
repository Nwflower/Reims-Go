package host

import (
	"encoding/json"
	"errors"
	"github.com/Nwflower/reims-go/pkg/drivertest/graphics"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/dataroot"
	"github.com/Nwflower/reims-go/internal/host"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

func TestDoctorFyRunReadinessIndependentOfDefault(t *testing.T) {
	cfg := &config.Config{DataRoot: t.TempDir()}
	dir := filepath.Join(cfg.RuntimesDir(), rt.FyRunKind, "test")
	check := func(state string, macOS bool) {
		t.Helper()
		got := withActiveRuntime(host.Report{Capabilities: host.Capabilities{PortableRuntime: true}}, cfg, dataroot.Status{})
		if got.FyRun.State != state || got.FyRun.MacOSQ35 != macOS || got.ActiveRuntime != nil ||
			got.Host.Capabilities.Runner != host.NotReady || (got.FyRun.Runtime == nil) != (state == host.NotReady) {
			t.Fatalf("unexpected doctor snapshot: %+v", got)
		}
	}
	check(host.NotReady, false)
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name string, data []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), data, 0700); err != nil {
			t.Fatal(err)
		}
	}
	manifest, err := json.Marshal(rt.Manifest{Kind: rt.FyRunKind, Commit: "test", Capabilities: []string{rt.FyRunMacOSCapability}})
	if err != nil {
		t.Fatal(err)
	}
	write("manifest.json", manifest)
	check(host.Failed, false)
	inst := rt.Installed{Kind: rt.FyRunKind, Dir: dir}
	write(filepath.Join("bin", filepath.Base(inst.ControlPath())), []byte("engine"))
	check(host.Ready, false)
	write("bin/reims_vgpu_c.dll", []byte("GPU"))
	if err := os.Mkdir(filepath.Join(dir, "share"), 0700); err != nil {
		t.Fatal(err)
	}
	write("share/ReimsGraphics.rom", []byte("ROM"))
	check(host.Ready, false)
	graphics.Write(t, dir, "v1")
	check(host.Ready, rt.HostRuntimePlatform() == "windows-x86_64")
	write("bin/reims_vgpu_c.dll", nil)
	check(host.Ready, false)
}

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
