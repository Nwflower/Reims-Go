package builtin

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/guesttools"
	"github.com/Nwflower/reims-go/internal/plugin"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

func TestFyRunAdapterGuestToolsNVMeAndServerRegistration(t *testing.T) {
	reg := plugin.NewRegistry(nil)
	t.Cleanup(reg.DisposeAll)

	gtSrv := guesttools.NewTransportServer(nil)
	if _, err := gtSrv.Start(-1); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = gtSrv.Close(context.Background()) })

	root := t.TempDir()
	vmDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(vmDir, "vm.toml"), []byte("[network]\nenabled = true\nmac = \"52:54:00:AB:CD:EF\"\n[display]\nresolution = \"1920x1080@60\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	imgPath := filepath.Join(root, "reimstools.img")
	builtImage := false

	cb := HostCallbacks{
		GetConfig: func() config.Config { return config.Config{DataRoot: root} },
		EnsureGuestTools: func() (*guesttools.Server, int, error) {
			return gtSrv, gtSrv.Port(), nil
		},
		LoadAndRegisterGuestTools: func(srv *guesttools.Server, port int, dir, name string) (guesttools.VMConfig, error) {
			cfg, err := guesttools.LoadOrCreateVMConfig(dir, name, "", port)
			if err == nil {
				srv.RegisterVM(cfg)
			}
			return cfg, err
		},
		GuestToolsImg: func(vmName string) string {
			return imgPath
		},
		BuildGuestToolsImage: func(vmName, dir string) error {
			builtImage = true
			return os.WriteFile(imgPath, []byte("reimstools-fat32"), 0o600)
		},
	}
	if err := RegisterAll(reg, cb, nil); err != nil {
		t.Fatalf("RegisterAll: %v", err)
	}
	reg.Reconcile(t.Context())

	adapter := &FyRunAdapter{Registry: reg, Callbacks: cb}
	intent, err := adapter.BuildLaunchIntent(t.Context(), FyRunLaunchRequest{
		VMName:           "tahoe",
		VMDir:            vmDir,
		AttachGuestTools: true,
		RuntimeCaps:      []string{"window-file-drop", "win32-unicode-input"},
		WindowTitle:      "macOS Tahoe",
		SSHPort:          2222,
		Intents: []plugin.StartIntent{
			{
				PluginID: "example.plugin",
				PortForwards: []plugin.PortForward{
					{HostPort: 8080, GuestPort: 80, Protocol: "tcp"},
				},
				Env: map[string]string{
					"REIMS_PLUGIN_EXAMPLE_PLUGIN_FLAG": "1",
					"UNSAFE_ENV":                       "blocked",
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("BuildLaunchIntent: %v", err)
	}

	if !builtImage {
		t.Fatal("expected missing Guest Tools image to be built")
	}
	if !intent.GuestToolsEnabled || intent.GatewayHostPort != gtSrv.Port() {
		t.Fatalf("GuestToolsEnabled=%v GatewayHostPort=%d, want true and %d", intent.GuestToolsEnabled, intent.GatewayHostPort, gtSrv.Port())
	}
	if !gtSrv.HasVM("tahoe") {
		t.Fatal("expected Guest Tools server to have tahoe registered")
	}
	if len(intent.ExtraNVMe) != 1 {
		t.Fatalf("ExtraNVMe = %+v, want 1 read-only REIMSTOOLS NVMe mount", intent.ExtraNVMe)
	}
	mount := intent.ExtraNVMe[0]
	if mount.Path != imgPath || !mount.ReadOnly || mount.Label != guesttools.ToolsVolumeName {
		t.Fatalf("unexpected REIMSTOOLS mount: %+v", mount)
	}
	if intent.NetworkMode != FyRunNetModeNAT || intent.NetModeFlag() != "nat" {
		t.Fatalf("NetworkMode=%q NetModeFlag=%q, want nat", intent.NetworkMode, intent.NetModeFlag())
	}
	if intent.MACAddress != "52:54:00:ab:cd:ef" {
		t.Fatalf("MACAddress = %q, want 52:54:00:ab:cd:ef", intent.MACAddress)
	}
	if intent.WindowTitle != "macOS Tahoe" || intent.DisplayResolution != "1920x1080" {
		t.Fatalf("WindowTitle=%q DisplayResolution=%q", intent.WindowTitle, intent.DisplayResolution)
	}
	if len(intent.PortForwards) != 2 {
		t.Fatalf("PortForwards = %+v, want 2 (ssh + plugin)", intent.PortForwards)
	}
	if intent.PortForwards[0].FlagValue() != "127.0.0.1:2222:22" || intent.PortForwards[0].Purpose != "ssh" {
		t.Fatalf("unexpected SSH port forward: %+v", intent.PortForwards[0])
	}
	if intent.PortForwards[1].FlagValue() != "127.0.0.1:8080:80" || intent.PortForwards[1].Purpose != "example.plugin" {
		t.Fatalf("unexpected plugin port forward: %+v", intent.PortForwards[1])
	}
	if intent.Env["REIMS_GO_DROP_URL"] != fmt.Sprintf("http://127.0.0.1:%d/v1/host-drop", gtSrv.Port()) || intent.Env["REIMS_GO_DROP_TOKEN"] == "" {
		t.Fatalf("missing host drop env: %v", intent.Env)
	}
	if intent.Env["REIMS_GO_INPUT_URL"] != fmt.Sprintf("http://127.0.0.1:%d/v1/host-text", gtSrv.Port()) || intent.Env["REIMS_GO_INPUT_TOKEN"] == "" {
		t.Fatalf("missing input bridge env: %v", intent.Env)
	}
	if intent.Env["REIMS_PLUGIN_EXAMPLE_PLUGIN_FLAG"] != "1" || intent.Env["UNSAFE_ENV"] != "" {
		t.Fatalf("unexpected plugin env filtering: %v", intent.Env)
	}
	if !slices.Contains(intent.EnvList(), "REIMS_PLUGIN_EXAMPLE_PLUGIN_FLAG=1") {
		t.Fatalf("EnvList missing expected key: %v", intent.EnvList())
	}
	if len(intent.Warnings) != 1 || !strings.Contains(intent.Warnings[0], "UNSAFE_ENV") {
		t.Fatalf("expected warning for rejected env var, got %v", intent.Warnings)
	}

	// Calling Cleanup tears down the Guest Tools registration cleanly and is idempotent.
	intent.Cleanup()
	intent.Cleanup()
	if gtSrv.HasVM("tahoe") {
		t.Fatal("expected Cleanup to unregister tahoe from Guest Tools server")
	}
}

func TestFyRunAdapterNpcapBridgeSwitchWiringAndCleanup(t *testing.T) {
	reg := plugin.NewRegistry(nil)
	t.Cleanup(reg.DisposeAll)

	root := t.TempDir()
	vmDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(vmDir, "vm.toml"), []byte("[network]\nenabled = false\nmac = \"02:11:22:33:44:55\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vmDir, ".reims-go-network.json"), []byte(`{"version":1,"mode":"bridge","uplink_guid":"{1111}"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	var prepared, released int
	cb := HostCallbacks{
		GetConfig: func() config.Config { return config.Config{DataRoot: root} },
		PrepareVMNetwork: func(_ context.Context, vmName string, _ bool) (func(), error) {
			if vmName != "bridged" {
				t.Fatalf("PrepareVMNetwork vmName = %q, want bridged", vmName)
			}
			prepared++
			return func() { released++ }, nil
		},
	}
	if err := RegisterAll(reg, cb, nil); err != nil {
		t.Fatal(err)
	}
	reg.Reconcile(t.Context())

	adapter := &FyRunAdapter{Registry: reg, Callbacks: cb}
	intent, err := adapter.BuildLaunchIntent(t.Context(), FyRunLaunchRequest{
		VMName: "bridged",
		VMDir:  vmDir,
	})
	if err != nil {
		t.Fatalf("BuildLaunchIntent: %v", err)
	}
	if prepared != 1 || released != 0 {
		t.Fatalf("prepared=%d released=%d, want 1, 0", prepared, released)
	}
	if intent.NetworkMode != FyRunNetModeBridge {
		t.Fatalf("NetworkMode = %q, want bridge", intent.NetworkMode)
	}
	if intent.BridgeSwitchEndpoint == "" || !strings.HasSuffix(intent.BridgeSwitchEndpoint, ".sock") {
		t.Fatalf("BridgeSwitchEndpoint = %q, want .sock path", intent.BridgeSwitchEndpoint)
	}
	if intent.NetModeFlag() != "switch:"+intent.BridgeSwitchEndpoint {
		t.Fatalf("NetModeFlag() = %q, want switch:%s", intent.NetModeFlag(), intent.BridgeSwitchEndpoint)
	}
	if intent.MACAddress != "02:11:22:33:44:55" {
		t.Fatalf("MACAddress = %q, want 02:11:22:33:44:55", intent.MACAddress)
	}

	intent.Cleanup()
	if released != 1 {
		t.Fatalf("released after Cleanup = %d, want 1", released)
	}

	// Disabling Npcap bridge plugin skips bridge switch wiring cleanly.
	if err := reg.SetDesired(t.Context(), IDNpcapBridge, false); err != nil {
		t.Fatal(err)
	}
	intentDisabled, err := adapter.BuildLaunchIntent(t.Context(), FyRunLaunchRequest{
		VMName: "bridged",
		VMDir:  vmDir,
	})
	if err != nil {
		t.Fatalf("BuildLaunchIntent(bridge disabled): %v", err)
	}
	defer intentDisabled.Cleanup()
	if intentDisabled.BridgeSwitchEndpoint != "" || intentDisabled.NetworkMode != FyRunNetModeOff {
		t.Fatalf("expected disabled bridge to skip switch endpoint, got mode=%q ep=%q", intentDisabled.NetworkMode, intentDisabled.BridgeSwitchEndpoint)
	}
	if len(intentDisabled.Warnings) == 0 {
		t.Fatal("expected warning when bridge record is present but Npcap bridge plugin is disabled")
	}
}

func TestFyRunAdapterCleansUpOnPartialFailure(t *testing.T) {
	reg := plugin.NewRegistry(nil)
	t.Cleanup(reg.DisposeAll)

	gtSrv := guesttools.NewTransportServer(nil)
	if _, err := gtSrv.Start(-1); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = gtSrv.Close(context.Background()) })

	root := t.TempDir()
	vmDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(vmDir, "vm.toml"), []byte("[network]\nenabled = false\nmac = \"02:aa:bb:cc:dd:ee\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vmDir, ".reims-go-network.json"), []byte(`{"version":1,"mode":"bridge","uplink_guid":"{2222}"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	cb := HostCallbacks{
		GetConfig: func() config.Config { return config.Config{DataRoot: root} },
		EnsureGuestTools: func() (*guesttools.Server, int, error) {
			return gtSrv, gtSrv.Port(), nil
		},
		LoadAndRegisterGuestTools: func(srv *guesttools.Server, port int, dir, name string) (guesttools.VMConfig, error) {
			cfg, err := guesttools.LoadOrCreateVMConfig(dir, name, "", port)
			if err == nil {
				srv.RegisterVM(cfg)
			}
			return cfg, err
		},
		PrepareVMNetwork: func(context.Context, string, bool) (func(), error) {
			return nil, errors.New("npcap driver unavailable")
		},
	}
	if err := RegisterAll(reg, cb, nil); err != nil {
		t.Fatal(err)
	}
	reg.Reconcile(t.Context())

	adapter := &FyRunAdapter{Registry: reg, Callbacks: cb}
	intent, err := adapter.BuildLaunchIntent(t.Context(), FyRunLaunchRequest{
		VMName: "fail-bridge",
		VMDir:  vmDir,
	})
	if err == nil || !strings.Contains(err.Error(), "npcap driver unavailable") {
		t.Fatalf("expected PrepareVMNetwork error, got intent=%+v err=%v", intent, err)
	}
	if gtSrv.HasVM("fail-bridge") {
		t.Fatal("expected partial-failure cleanup to unregister Guest Tools VM")
	}

	// Verify LIFO cleanup order and late-registration immediate execution.
	var order []string
	manual := &FyRunLaunchIntent{}
	manual.OnCleanup(func() { order = append(order, "first") })
	manual.OnCleanup(func() { order = append(order, "second") })
	manual.Cleanup()
	manual.OnCleanup(func() { order = append(order, "late") })
	if !slices.Equal(order, []string{"second", "first", "late"}) {
		t.Fatalf("cleanup order = %v, want [second first late]", order)
	}
}

func TestBeforeStartHooksEmitNoQEMUArgsForFyRun(t *testing.T) {
	reg := plugin.NewRegistry(nil)
	t.Cleanup(reg.DisposeAll)

	gtSrv := guesttools.NewTransportServer(nil)
	if _, err := gtSrv.Start(-1); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = gtSrv.Close(context.Background()) })

	root := t.TempDir()
	vmDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(vmDir, "vm.toml"), []byte("[network]\nenabled = false\nmac = \"02:00:00:00:00:09\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vmDir, ".reims-go-network.json"), []byte(`{"version":1,"mode":"bridge","uplink_guid":"{3333}"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	cb := HostCallbacks{
		GetConfig: func() config.Config { return config.Config{DataRoot: root} },
		EnsureGuestTools: func() (*guesttools.Server, int, error) {
			return gtSrv, gtSrv.Port(), nil
		},
		LoadAndRegisterGuestTools: func(srv *guesttools.Server, port int, dir, name string) (guesttools.VMConfig, error) {
			cfg, err := guesttools.LoadOrCreateVMConfig(dir, name, "", port)
			if err == nil {
				srv.RegisterVM(cfg)
			}
			return cfg, err
		},
		GuestToolsImg: func(vmName string) string {
			return filepath.Join(root, "reimstools.img")
		},
	}
	if err := RegisterAll(reg, cb, nil); err != nil {
		t.Fatal(err)
	}
	reg.Reconcile(t.Context())

	intents, err := reg.Hooks().DispatchBeforeStart(t.Context(), plugin.BeforeStartPayload{
		VMName:      "fyrun-vm",
		VMDir:       vmDir,
		DriverID:    IDDriverReimsMacOS,
		RuntimeKind: rt.FyRunKind,
		ExtraArgs:   "-drive id=reimstools,file=old.img",
		RuntimeCaps: []string{"window-file-drop", "win32-unicode-input"},
	})
	if err != nil {
		t.Fatalf("DispatchBeforeStart: %v", err)
	}
	for _, in := range intents {
		if len(in.Args) > 0 {
			t.Fatalf("plugin %s emitted QEMU argv fragments under FyRun: %+v", in.PluginID, in.Args)
		}
	}
	if !gtSrv.HasVM("fyrun-vm") {
		t.Fatal("expected Guest Tools hook to still register VM under FyRun")
	}
}

func TestFyRunAdapterValidationFailsClosed(t *testing.T) {
	vmDir := t.TempDir()
	adapter := &FyRunAdapter{}
	netOff := false

	cases := []struct {
		name string
		req  FyRunLaunchRequest
	}{
		{"missing_name", FyRunLaunchRequest{VMDir: vmDir}},
		{"missing_dir", FyRunLaunchRequest{VMName: "mac"}},
		{"bad_resolution", FyRunLaunchRequest{VMName: "mac", VMDir: vmDir, DisplayResolution: "320x240"}},
		{"control_title", FyRunLaunchRequest{VMName: "mac", VMDir: vmDir, WindowTitle: "bad\ntitle"}},
		{"ssh_without_net", FyRunLaunchRequest{VMName: "mac", VMDir: vmDir, NetworkEnabled: &netOff, SSHPort: 2222}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := adapter.BuildLaunchIntent(t.Context(), tc.req); err == nil {
				t.Fatalf("BuildLaunchIntent(%+v) succeeded, want validation error", tc.req)
			}
		})
	}
}
