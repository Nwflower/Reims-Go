package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/dataroot"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/guesttools"
	vmlifecycle "github.com/Nwflower/reims-go/internal/lifecycle"
	"github.com/Nwflower/reims-go/internal/plugin"
)

func TestVMTimezone(t *testing.T) {
	const driverID = driver.BuiltinReimsMacOSDriverID
	vm := folderTestVM(t, t.TempDir())
	drv := &appSecondDriver{id: driverID, vms: []driver.VMInfo{{Name: vm.Name, DriverID: driverID, Directory: vm.Directory, State: "running"}}}
	reg := plugin.NewRegistry(nil)
	if err := reg.Register(plugin.PluginDef{
		Manifest: plugin.Manifest{ID: "test.timezone", Version: "1.0.0"}, Source: plugin.SourceBuiltin, Desired: true,
		Activate: func(_ context.Context, scope *plugin.Scope) error {
			reg.RegisterGuestDriver(scope, driverID, drv)
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	reg.Reconcile(context.Background())
	srv := guesttools.NewTransportServer(nil)
	port, err := srv.Start(-1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close(context.Background()) })
	a := &App{
		cfg: &config.Config{}, guestTools: srv,
		lifecycleSvc: vmlifecycle.New(reg, driver.NewRouter(reg, nil), nil),
	}

	initial, err := a.GetVMTimezone(vm.Name)
	if err != nil || initial.Mode != "host" || initial.EffectiveTimezone != initial.HostTimezone ||
		!initial.Running || initial.RequiredAgentVersion != 11 || initial.GuestConnected {
		t.Fatalf("initial timezone = %+v, %v", initial, err)
	}
	if _, err := os.Stat(filepath.Join(vm.Directory, guesttools.ConfigFileName)); !os.IsNotExist(err) {
		t.Fatalf("reading timezone created a config: %v", err)
	}

	cfg, err := guesttools.LoadOrCreateVMConfig(vm.Directory, vm.Name, t.TempDir(), port)
	if err != nil {
		t.Fatal(err)
	}
	cfg.PreventSleep = true
	if err := guesttools.SaveVMConfig(vm.Directory, cfg); err != nil {
		t.Fatal(err)
	}
	srv.RegisterVM(cfg)
	checkLiveTimezone := func(t *testing.T, want string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/v1/config", port), nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+cfg.Token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var live struct {
			Timezone string `json:"timezone"`
		}
		if err := json.NewDecoder(res.Body).Decode(&live); err != nil || res.StatusCode != http.StatusOK || live.Timezone != want {
			t.Fatalf("live config = %+v, HTTP %d, %v, want timezone %q", live, res.StatusCode, err, want)
		}
	}
	for _, tc := range []struct{ setting, mode, custom, effective string }{
		{"host", "host", "", initial.HostTimezone},
		{"off", "off", "", ""},
		{"America/Argentina/Buenos_Aires", "custom", "America/Argentina/Buenos_Aires", "America/Argentina/Buenos_Aires"},
		{"", "host", "", initial.HostTimezone},
	} {
		got, err := a.SetVMTimezone(vm.Name, tc.setting)
		if err != nil || got.Mode != tc.mode || got.Timezone != tc.custom || got.EffectiveTimezone != tc.effective {
			t.Fatalf("set %q = %+v, %v", tc.setting, got, err)
		}
		stored, _, err := guesttools.ReadVMConfigStrict(vm.Directory)
		if err != nil || stored.GuestTimezone != tc.setting || stored.Token != cfg.Token ||
			stored.Port != cfg.Port || stored.SharedDir != cfg.SharedDir || !stored.PreventSleep {
			t.Fatalf("stored timezone = %q, other settings preserved = %v, %v",
				stored.GuestTimezone, stored.Token == cfg.Token && stored.Port == cfg.Port && stored.SharedDir == cfg.SharedDir && stored.PreventSleep, err)
		}
		persisted, err := a.GetVMTimezoneWithDriver(driverID, vm.Name)
		if err != nil || persisted.Mode != tc.mode || persisted.EffectiveTimezone != tc.effective {
			t.Fatalf("get after set = %+v, %v", persisted, err)
		}
		checkLiveTimezone(t, tc.effective)
	}
	if _, err := a.SetVMTimezoneWithDriver(driverID, vm.Name, "../Asia/Shanghai"); err == nil {
		t.Fatal("accepted invalid timezone")
	}
	stored, _, err := guesttools.ReadVMConfigStrict(vm.Directory)
	if err != nil || stored.GuestTimezone != "" {
		t.Fatalf("invalid timezone changed persisted setting: %q, %v", stored.GuestTimezone, err)
	}
	t.Run("guest_apply_failed", func(t *testing.T) {
		req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/v1/status", port),
			bytes.NewBufferString(`{"agent_version":11,"timezone_helper_ready":true,"timezone_error":"apply_failed"}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+cfg.Token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		status, err := a.GetVMTimezoneWithDriver(driverID, vm.Name)
		if err != nil || res.StatusCode != http.StatusOK || !status.GuestConnected ||
			!status.HelperReady || status.TimezoneError != "apply_failed" {
			t.Fatalf("guest timezone status = %+v, HTTP %d, %v", status, res.StatusCode, err)
		}
	})
	t.Run("read_only", func(t *testing.T) {
		path := filepath.Join(vm.Directory, guesttools.ConfigFileName)
		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		a.root = dataroot.Status{ReadOnly: true, Reason: dataroot.ReasonNewer}
		if got, err := a.SetVMTimezoneWithDriver(driverID, vm.Name, "off"); err == nil || got != (VMTimezoneStatus{}) {
			t.Fatalf("set on read-only root = %+v, %v", got, err)
		}
		after, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatalf("read-only update changed config on disk: %v", err)
		}
		checkLiveTimezone(t, initial.HostTimezone)
	})
}
