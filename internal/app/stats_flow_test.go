package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/guesttools"
	vmlifecycle "github.com/Nwflower/reims-go/internal/lifecycle"
	"github.com/Nwflower/reims-go/internal/plugin"
)

func TestVMStatsAndDetailReportLiveGuestToolsStatus(t *testing.T) {
	cfg := &config.Config{DataRoot: t.TempDir()}
	vm := folderTestVM(t, cfg.DataRoot)
	srv := guesttools.NewTransportServer(nil)
	port, err := srv.Start(-1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close(context.Background()) })
	token := strings.Repeat("a", 64)
	guestCfg := guesttools.VMConfig{VMName: vm.Name, Token: token, Port: port}
	if err := guesttools.SaveVMConfig(vm.Directory, guestCfg); err != nil {
		t.Fatal(err)
	}
	srv.RegisterVM(guestCfg)
	drv := &appSecondDriver{
		id:  driver.BuiltinReimsMacOSDriverID,
		vms: []driver.VMInfo{{Name: vm.Name, DriverID: driver.BuiltinReimsMacOSDriverID, Directory: vm.Directory, State: "running"}},
	}
	reg := plugin.NewRegistry(nil)
	if err := reg.Register(plugin.PluginDef{
		Manifest: plugin.Manifest{ID: "test.macos", Version: "1.0.0"},
		Source:   plugin.SourceBuiltin,
		Desired:  true,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			reg.RegisterGuestDriver(sc, drv.id, drv)
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	reg.Reconcile(context.Background())
	router := driver.NewRouter(reg, nil)
	now := time.Now()
	a := &App{cfg: cfg, guestTools: srv, lifecycleSvc: vmlifecycle.New(reg, router, nil), vm: vmInventoryController{lastVMsAt: now}}
	for _, tc := range []struct {
		name    string
		field   string
		version int
		denied  bool
	}{
		{"denied", `,"drop_mount_denied":true`, guesttools.DropNetworkVolumesAgentVersion, true},
		{"allowed_again", `,"drop_mount_denied":false`, guesttools.DropNetworkVolumesAgentVersion, false},
		{"denied_again", `,"drop_mount_denied":true`, guesttools.DropNetworkVolumesAgentVersion, true},
		{"older_agent", "", guesttools.SharedFolderWebDAVAgentVersion, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := fmt.Sprintf(`{"mount_mode":"webdav","agent_version":%d%s}`, tc.version, tc.field)
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/v1/status", port), strings.NewReader(payload))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+token)
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if res.StatusCode != http.StatusOK {
				t.Fatalf("agent status: %s", res.Status)
			}
			stats, err := a.GetVMStats("", vm.Name)
			if err != nil || !stats.GuestToolsConnected || stats.GuestToolsAgentVersion != tc.version || stats.GuestToolsDropAccessDenied != tc.denied {
				t.Fatalf("VM stats: %+v, %v", stats, err)
			}
			detail, err := a.GetVMDetail(vm.Name)
			if err != nil || !detail.GuestToolsConnected || detail.GuestToolsAgentVersion != tc.version || detail.GuestToolsDropAccessDenied != tc.denied {
				t.Fatalf("VM detail: %+v, %v", detail, err)
			}
			for _, value := range []any{stats, detail} {
				encoded, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				var wire struct {
					Version int   `json:"guest_tools_agent_version"`
					Denied  *bool `json:"guest_tools_drop_access_denied"`
				}
				if err := json.Unmarshal(encoded, &wire); err != nil {
					t.Fatal(err)
				}
				if wire.Version != tc.version || wire.Denied == nil || *wire.Denied != tc.denied {
					t.Fatalf("%T JSON must include version %d and explicit denial %t: %s", value, tc.version, tc.denied, encoded)
				}
			}
		})
	}
}
