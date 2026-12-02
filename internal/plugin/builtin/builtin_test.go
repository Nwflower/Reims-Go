package builtin

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/guesttools"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/plugin"
)

func TestBuiltinClipboardAndInputLifecycleZeroResidue(t *testing.T) {
	reg := plugin.NewRegistry(nil)
	gtSrv := guesttools.NewTransportServer(nil)
	if _, err := gtSrv.Start(-1); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gtSrv.Close(context.Background()) }()

	cb := HostCallbacks{
		GetConfig: func() config.Config { return config.Config{DataRoot: t.TempDir()} },
		EnsureGuestTools: func() (*guesttools.Server, int, error) {
			return gtSrv, gtSrv.Port(), nil
		},
	}
	if err := RegisterAll(reg, cb, nil); err != nil {
		t.Fatalf("RegisterAll: %v", err)
	}
	reg.Reconcile(context.Background())

	// Clipboard extension should be active and have mounted /v1/clipboard + watcher.
	if !reg.IsActive(IDGuestTools) || !reg.IsActive(IDClipboard) {
		t.Fatalf("expected guest-tools and clipboard active")
	}
	if !gtSrv.HasRoute("/v1/clipboard") || !gtSrv.IsClipboardActive() {
		t.Fatal("expected clipboard route mounted while builtin.bridge.clipboard is active")
	}

	// Disable clipboard live -> route removed, watcher stopped, zero residue!
	if err := reg.SetDesired(context.Background(), IDClipboard, false); err != nil {
		t.Fatal(err)
	}
	if gtSrv.HasRoute("/v1/clipboard") || gtSrv.IsClipboardActive() {
		t.Fatal("expected zero clipboard route residue after disabling builtin.bridge.clipboard")
	}
	deadline := time.Now().Add(2 * time.Second)
	for gtSrv.IsClipboardWatcherRunning() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if gtSrv.IsClipboardWatcherRunning() {
		t.Fatal("expected clipboard watcher stopped after disable")
	}

	// Re-enable clipboard -> active again.
	if err := reg.SetDesired(context.Background(), IDClipboard, true); err != nil {
		t.Fatal(err)
	}
	if !gtSrv.HasRoute("/v1/clipboard") {
		t.Fatal("expected clipboard route restored on re-enable")
	}

	// Disabling transport service cascades and disables clipboard cleanly.
	if err := reg.SetDesired(context.Background(), IDGuestTools, false); err != nil {
		t.Fatal(err)
	}
	if reg.IsActive(IDClipboard) || gtSrv.HasRoute("/v1/clipboard") {
		t.Fatal("disabling guest-tools transport must cascade-unload clipboard")
	}

	// Input service disables cleanly with zero hook residue.
	if raw, ok := reg.LookupService(ServiceHostInput); !ok || raw == nil {
		t.Fatal("expected host.input service provided")
	}
	if err := reg.SetDesired(context.Background(), IDInput, false); err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.LookupService(ServiceHostInput); ok {
		t.Fatal("expected host.input service removed after disable")
	}
}

func TestInputServiceTypeCheck(t *testing.T) {
	_ = host.NewInputService(nil)
}

func TestGuestToolsInputBridgeEnvGating(t *testing.T) {
	reg := plugin.NewRegistry(nil)
	gtSrv := guesttools.NewTransportServer(nil)
	if _, err := gtSrv.Start(-1); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gtSrv.Close(context.Background()) }()

	cb := HostCallbacks{
		GetConfig: func() config.Config { return config.Config{DataRoot: t.TempDir()} },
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
	}
	if err := RegisterAll(reg, cb, nil); err != nil {
		t.Fatalf("RegisterAll: %v", err)
	}
	reg.Reconcile(context.Background())

	vmDir := t.TempDir()
	dispatch := func(caps []string) map[string]string {
		intents, err := reg.Hooks().DispatchBeforeStart(context.Background(), plugin.BeforeStartPayload{
			VMName:      "mac",
			VMDir:       vmDir,
			DriverID:    IDDriverReimsMacOS,
			RuntimeCaps: caps,
		})
		if err != nil {
			t.Fatalf("DispatchBeforeStart: %v", err)
		}
		for _, in := range intents {
			if in.PluginID == IDGuestTools {
				return in.Env
			}
		}
		return nil
	}

	// Runtime without safe win32-unicode-input capability (e.g. runtime-3731afd-p3)
	// must NOT receive REIMS_GO_INPUT_URL / REIMS_GO_INPUT_TOKEN.
	if env := dispatch(nil); env["REIMS_GO_INPUT_URL"] != "" || env["REIMS_GO_INPUT_TOKEN"] != "" {
		t.Fatalf("without capability: unexpected input bridge env %v", env)
	}

	if env := dispatch([]string{"win32-unicode-input"}); env["REIMS_GO_DROP_URL"] != "" || env["REIMS_GO_DROP_TOKEN"] != "" {
		t.Fatal("drop environment injected without window-file-drop")
	}
	checkDrop := func() {
		t.Helper()
		env := dispatch([]string{"window-file-drop"})
		want := gtSrv.HostDropToken("", "mac")
		if want == "" || env["REIMS_GO_DROP_TOKEN"] != want || env["REIMS_GO_DROP_URL"] != fmt.Sprintf("http://127.0.0.1:%d/v1/host-drop", gtSrv.Port()) {
			t.Fatal("incorrect host drop environment")
		}
	}
	checkDrop()

	// Fixed runtime + active builtin.input plugin -> env vars injected.
	env := dispatch([]string{"win32-unicode-input"})
	if env["REIMS_GO_INPUT_URL"] == "" || env["REIMS_GO_INPUT_TOKEN"] == "" {
		t.Fatalf("with capability and active input plugin: missing input bridge env %v", env)
	}

	// Disabling builtin.input stops injecting REIMS_GO_INPUT_URL / TOKEN even on fixed runtime.
	if err := reg.SetDesired(context.Background(), IDInput, false); err != nil {
		t.Fatal(err)
	}
	checkDrop()
	if env := dispatch([]string{"win32-unicode-input"}); env["REIMS_GO_INPUT_URL"] != "" || env["REIMS_GO_INPUT_TOKEN"] != "" {
		t.Fatalf("with input plugin disabled: unexpected input bridge env %v", env)
	}
}

// The core plugin is the host itself: user-facing lists leave it out, while
// lookups by ID and the full registry listing still see it.
func TestCorePluginHiddenFromVisibleList(t *testing.T) {
	reg := plugin.NewRegistry(nil)
	if err := RegisterAll(reg, HostCallbacks{}, nil); err != nil {
		t.Fatalf("RegisterAll: %v", err)
	}
	reg.Reconcile(context.Background())
	has := func(list []plugin.PluginInfo, id string) bool {
		for _, p := range list {
			if p.ID == id {
				return true
			}
		}
		return false
	}
	visible := reg.ListVisible()
	if has(visible, IDCore) {
		t.Fatal("ListVisible must not include the core plugin")
	}
	if !has(visible, IDGuestTools) || len(visible) != len(reg.List())-1 {
		t.Fatalf("ListVisible = %d plugins, List = %d", len(visible), len(reg.List()))
	}
	if info, ok := reg.Info(IDCore); !ok || !info.System {
		t.Fatalf("Info(core) = %+v, %v", info, ok)
	}
}
