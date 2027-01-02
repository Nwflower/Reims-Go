package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/dataroot"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/guesttools"
	vmlifecycle "github.com/Nwflower/reims-go/internal/lifecycle"
	"github.com/Nwflower/reims-go/internal/plugin"
)

func TestAppHostDNSConfig(t *testing.T) {
	a := &App{cfg: &config.Config{DataRoot: t.TempDir()}}
	if got := a.GetHostDNSConfig(); got.Mode != "system" || got.DoHURL != guesttools.DefaultHostDNSDoHURL {
		t.Fatalf("default host DNS = %+v", got)
	}
	valid := guesttools.HostDNSConfig{Mode: "doh", DoHURL: "https://resolver.example.test/custom"}
	if err := a.SetHostDNSConfig(valid); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []guesttools.HostDNSConfig{
		{Mode: "auto"}, {Mode: "doh", DoHURL: "http://resolver.example.test"},
		{Mode: "doh", DoHURL: "https:///dns-query"},
	} {
		if err := a.SetHostDNSConfig(bad); err == nil {
			t.Fatalf("accepted invalid config %+v", bad)
		}
		if _, err := a.TestHostDNS(bad); err == nil {
			t.Fatalf("tested invalid config %+v", bad)
		}
	}
	if got := a.GetHostDNSConfig(); got != valid {
		t.Fatalf("host DNS = %+v, want %+v", got, valid)
	}
	persisted, err := config.Load(filepath.Join(a.cfg.DataRoot, "reims-go.json"))
	if err != nil || persisted.HostDNSMode != valid.Mode || persisted.HostDNSDoHURL != valid.DoHURL {
		t.Fatalf("persisted host DNS = %+v, %v", persisted, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	a.ctx = ctx
	if _, err := a.TestHostDNS(valid); !errors.Is(err, context.Canceled) {
		t.Fatalf("connection test should honor app context, got %v", err)
	}
}

func TestAppGuestToolsHostDNSRejectsReadOnlyDataRoot(t *testing.T) {
	a := &App{
		cfg:  &config.Config{DataRoot: t.TempDir()},
		root: dataroot.Status{ReadOnly: true, Reason: dataroot.ReasonNewer},
	}
	if err := a.SetGuestToolsHostDNS("dns-vm", true); err == nil || !strings.Contains(err.Error(), "E_DATAROOT_NEWER") {
		t.Fatalf("expected read-only data root error, got %v", err)
	}
}

func TestAppGuestToolsHostDNSToggle(t *testing.T) {
	const driverID = driver.BuiltinReimsMacOSDriverID
	const name = "dns-vm"
	vmDir := t.TempDir()
	vmConfigPath := filepath.Join(vmDir, "vm.toml")
	const vmConfig = "vm config kept intact"
	if err := os.WriteFile(vmConfigPath, []byte(vmConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	drv := &appSecondDriver{id: driverID, vms: []driver.VMInfo{
		{Name: name, DriverID: driverID, Directory: vmDir, State: "stopped"},
	}}
	reg := plugin.NewRegistry(nil)
	if err := reg.Register(plugin.PluginDef{
		Manifest: plugin.Manifest{ID: "test.host-dns", Version: "1.0.0"},
		Source:   plugin.SourceBuiltin,
		Desired:  true,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			reg.RegisterGuestDriver(sc, driverID, drv)
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	reg.Reconcile(t.Context())

	srv := guesttools.NewTransportServer(nil)
	port, err := srv.Start(-1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close(context.Background()) })
	a := &App{cfg: &config.Config{DataRoot: t.TempDir()}, guestTools: srv,
		lifecycleSvc: vmlifecycle.New(reg, driver.NewRouter(reg, nil), nil)}
	imagePath := a.guestToolsImagePath(name)
	// This test exercises DNS changes on a VM that already has an agent.
	installed, err := guesttools.LoadOrCreateVMConfig(vmDir, name, a.vmSharedDir(name), port)
	if err != nil {
		t.Fatal(err)
	}
	srv.RegisterVM(installed)
	const imageContents = "existing REIMSTOOLS image"
	token := installed.Token
	for _, enabled := range []bool{true, false} {
		if !enabled {
			report := func(body string) {
				t.Helper()
				req, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
					fmt.Sprintf("http://127.0.0.1:%d/v1/status", port), strings.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Authorization", "Bearer "+token)
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				resp.Body.Close()
				if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
					t.Fatalf("status report returned %d", resp.StatusCode)
				}
			}
			report(`{"host_dns_active":true}`)
			if err := a.SetGuestToolsHostDNS(name, false); err == nil {
				t.Fatal("disabled the host endpoint while macOS still pointed to the proxy")
			}
			cfg, _, err := guesttools.ReadVMConfigStrict(vmDir)
			if err != nil || !cfg.HostDNSEnabled {
				t.Fatalf("failed disable changed the DNS policy, err = %v", err)
			}
			report(`{"host_dns_active":false}`)
			if _, err := os.Stat(imagePath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("toggle created REIMSTOOLS image: %v", err)
			}
			if err := os.MkdirAll(filepath.Dir(imagePath), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(imagePath, []byte(imageContents), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := a.SetGuestToolsHostDNS(name, enabled); err != nil {
			t.Fatal(err)
		}
		cfg, ok, err := guesttools.ReadVMConfigStrict(vmDir)
		if err != nil || !ok || cfg.HostDNSEnabled != enabled {
			t.Fatalf("VM config = %+v, exists %v, error %v", cfg, ok, err)
		}
		if token != "" && cfg.Token != token {
			t.Fatal("toggling DNS changed the guest token")
		}
		token = cfg.Token
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
			fmt.Sprintf("http://127.0.0.1:%d/v1/config", port), nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+cfg.Token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var live GuestToolsHostDNSStatus
		err = json.NewDecoder(resp.Body).Decode(&live)
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK || live.HostDNSEnabled != enabled {
			t.Fatalf("live config = %+v, HTTP %d, error %v", live, resp.StatusCode, err)
		}
		if status, err := a.GetGuestToolsHostDNS(name); err != nil || status.HostDNSEnabled != enabled {
			t.Fatalf("app status = %+v, %v", status, err)
		}
	}
	if got, err := os.ReadFile(imagePath); err != nil || string(got) != imageContents {
		t.Fatalf("toggle changed the existing REIMSTOOLS image: %q, %v", got, err)
	}
	if data, err := os.ReadFile(vmConfigPath); err != nil || string(data) != vmConfig {
		t.Fatalf("vm.toml changed: %q, %v", data, err)
	}
}
