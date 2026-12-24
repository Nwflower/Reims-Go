package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/pkg/pluginproto"
)

const testProviderRef = "test.uplink/socks"

// fakeUplink stands in for a Sidecar that serves a VM's frame channel.
type fakeUplink struct {
	mu       sync.Mutex
	attached []pluginproto.NetworkAttachParams
	detached []pluginproto.NetworkDetachParams
	noSocket bool
	err      error
	onAttach func(pluginproto.NetworkAttachParams)
}

func (f *fakeUplink) Attach(_ context.Context, req pluginproto.NetworkAttachParams) error {
	f.mu.Lock()
	f.attached = append(f.attached, req)
	hook := f.onAttach
	f.mu.Unlock()
	if hook != nil {
		hook(req)
	}
	if f.err != nil {
		return f.err
	}
	if f.noSocket {
		return nil
	}
	return os.WriteFile(req.SocketPath, nil, 0o600)
}

func (f *fakeUplink) Detach(_ context.Context, req pluginproto.NetworkDetachParams) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.detached = append(f.detached, req)
	return nil
}

func (f *fakeUplink) calls() (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.attached), len(f.detached)
}

func newProviderTestApp(t *testing.T) (*App, *fakeUplink, *plugin.Manager) {
	t.Helper()
	a := &App{cfg: &config.Config{DataRoot: t.TempDir(), Locale: i18n.EnUS}}
	mgr, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: a.cfg.DataRoot, HostVersion: "0.3.1"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Close)
	a.pluginMgr = mgr
	up := &fakeUplink{}
	contrib := plugin.NetworkProviderContribution{ID: "socks", Title: plugin.LocalizedText{EnUS: "SOCKS gateway", ZhCN: "SOCKS 网关"}}
	if err := mgr.Registry().Register(plugin.PluginDef{
		Manifest: plugin.Manifest{
			Schema: 1, ID: "test.uplink", Version: "1.0.0", Name: plugin.LocalizedText{EnUS: "Uplink"},
			Permissions: []string{"vm:network"},
			Contributes: plugin.Contributes{NetworkProviders: []plugin.NetworkProviderContribution{contrib}},
		},
		Source:  plugin.SourceDevLink,
		Trust:   plugin.TrustDev,
		Desired: true,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			sc.Registry().RegisterNetworkProvider(sc, contrib, up)
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	mgr.Registry().Reconcile(t.Context())
	return a, up, mgr
}

func codedError(t *testing.T, err error, code string) {
	t.Helper()
	var coded *i18n.CodedError
	if !errors.As(err, &coded) || coded.Code != code {
		t.Fatalf("error = %v, want %s", err, code)
	}
}

func TestListNetworkProvidersFollowsThePlugin(t *testing.T) {
	a, _, mgr := newProviderTestApp(t)
	got := a.ListNetworkProviders()
	if len(got) != 1 || got[0].Ref != testProviderRef || got[0].PluginID != "test.uplink" || got[0].Title != "SOCKS gateway" {
		t.Fatalf("providers = %+v", got)
	}
	if err := mgr.Registry().SetDesired(t.Context(), "test.uplink", false); err != nil {
		t.Fatal(err)
	}
	mgr.Registry().Reconcile(t.Context())
	if got := a.ListNetworkProviders(); len(got) != 0 {
		t.Fatalf("a disabled plugin must leave no provider, got %+v", got)
	}
	_, err := a.requireNetworkProvider(testProviderRef)
	codedError(t, err, "E_NETWORK_PROVIDER_UNAVAILABLE")
	_, err = a.requireNetworkProvider("not a ref")
	codedError(t, err, "E_NETWORK_PROVIDER_INVALID")
}

func TestAttachReplacesStaleSocketAndDetachReleasesIt(t *testing.T) {
	a, up, _ := newProviderTestApp(t)
	sock := filepath.Join(t.TempDir(), "uplink.sock")
	if err := os.WriteFile(sock, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	up.onAttach = func(req pluginproto.NetworkAttachParams) {
		if _, err := os.Stat(req.SocketPath); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the host must remove a stale channel file before the first attach: %v", err)
		}
	}
	if err := a.attachProviderNetwork(t.Context(), "Lab", testProviderRef, sock, "52:54:00:AB:CD:EF"); err != nil {
		t.Fatal(err)
	}
	req := up.attached[0]
	if req.ProviderID != "socks" || req.Ref.Name != "Lab" || req.Transport != pluginproto.NetworkTransportQEMUStream || req.GuestMAC != "52:54:00:ab:cd:ef" {
		t.Fatalf("attach request = %+v", req)
	}
	if link, _, ok := a.net.providers.get(vmKey("Lab")); !ok || link.provider != testProviderRef {
		t.Fatalf("link = %+v, %v", link, ok)
	}
	// A second attach of a linked VM must not touch the file the provider owns.
	up.onAttach = nil
	if err := a.attachProviderNetwork(t.Context(), "Lab", testProviderRef, sock, "52:54:00:ab:cd:ef"); err != nil {
		t.Fatal(err)
	}
	a.stopPacketBridge("Lab")
	if attached, detached := up.calls(); attached != 2 || detached != 1 {
		t.Fatalf("calls attach=%d detach=%d", attached, detached)
	}
	if _, _, ok := a.net.providers.get(vmKey("Lab")); ok {
		t.Fatal("stopping the VM's channel must drop the link")
	}
	a.stopPacketBridge("Lab")
	if _, detached := up.calls(); detached != 1 {
		t.Fatal("detaching a VM that is not attached must not call the provider")
	}
}

func TestAttachFailsClosed(t *testing.T) {
	t.Run("provider error", func(t *testing.T) {
		a, up, _ := newProviderTestApp(t)
		up.err = errors.New("upstream proxy is unreachable")
		err := a.attachProviderNetwork(t.Context(), "Lab", testProviderRef, filepath.Join(t.TempDir(), "u.sock"), "52:54:00:12:34:56")
		codedError(t, err, "E_NETWORK_PROVIDER_ATTACH")
		if _, _, ok := a.net.providers.get(vmKey("Lab")); ok {
			t.Fatal("a failed attach must not be recorded")
		}
	})
	t.Run("no listener", func(t *testing.T) {
		a, up, _ := newProviderTestApp(t)
		up.noSocket = true
		err := a.attachProviderNetwork(t.Context(), "Lab", testProviderRef, filepath.Join(t.TempDir(), "u.sock"), "52:54:00:12:34:56")
		codedError(t, err, "E_NETWORK_PROVIDER_ATTACH")
		if _, detached := up.calls(); detached != 1 {
			t.Fatal("a provider that claims to listen without a socket must be released")
		}
	})
	t.Run("stopped during attach", func(t *testing.T) {
		a, up, _ := newProviderTestApp(t)
		up.onAttach = func(pluginproto.NetworkAttachParams) { a.detachProviderNetwork("Lab") }
		err := a.attachProviderNetwork(t.Context(), "Lab", testProviderRef, filepath.Join(t.TempDir(), "u.sock"), "52:54:00:12:34:56")
		codedError(t, err, "E_NETWORK_PROVIDER_ATTACH")
		if _, _, ok := a.net.providers.get(vmKey("Lab")); ok {
			t.Fatal("an attach that raced a stop must undo itself")
		}
		if _, detached := up.calls(); detached != 1 {
			t.Fatal("the raced attach must be detached")
		}
	})
	t.Run("plugin missing", func(t *testing.T) {
		a := &App{cfg: &config.Config{DataRoot: t.TempDir()}}
		err := a.attachProviderNetwork(t.Context(), "Lab", testProviderRef, filepath.Join(t.TempDir(), "u.sock"), "52:54:00:12:34:56")
		codedError(t, err, "E_NETWORK_PROVIDER_UNAVAILABLE")
	})
}

func TestStaleLinksAttachAgainAfterTheSidecarExits(t *testing.T) {
	a, _, _ := newProviderTestApp(t)
	if err := a.attachProviderNetwork(t.Context(), "Lab", testProviderRef, filepath.Join(t.TempDir(), "u.sock"), "52:54:00:12:34:56"); err != nil {
		t.Fatal(err)
	}
	a.net.providers.markStale("other.plugin")
	if link, _, _ := a.net.providers.get(vmKey("Lab")); link.stale {
		t.Fatal("another plugin's exit must not mark this link")
	}
	a.net.providers.markStale("test.uplink")
	if link, _, _ := a.net.providers.get(vmKey("Lab")); !link.stale {
		t.Fatal("the provider's own exit must mark its links stale")
	}
}

func TestSyncProviderVMAttachesMissingAndStaleLinksOnly(t *testing.T) {
	a, up, mgr := newProviderTestApp(t)
	vm := providerVM{name: "Lab", dir: t.TempDir(), provider: testProviderRef, sock: filepath.Join(t.TempDir(), "u.sock"), mac: "52:54:00:12:34:56", netdev: "reimsbridge0"}
	a.syncProviderVM(t.Context(), vm)
	a.syncProviderVM(t.Context(), vm)
	if attached, _ := up.calls(); attached != 1 {
		t.Fatalf("a current link must not be attached again, attach calls = %d", attached)
	}
	a.net.providers.markStale("test.uplink")
	a.syncProviderVM(t.Context(), vm)
	if attached, _ := up.calls(); attached != 2 {
		t.Fatalf("a stale link must be attached again, attach calls = %d", attached)
	}
	if link, _, _ := a.net.providers.get(vmKey("Lab")); link.stale {
		t.Fatal("re-attaching must clear the stale mark")
	}

	broken := vm
	broken.name, broken.err = "Broken", errors.New("legacy channel")
	a.syncProviderVM(t.Context(), broken)
	if attached, _ := up.calls(); attached != 2 {
		t.Fatal("a VM whose channel cannot be read must not be attached")
	}

	if err := mgr.Registry().SetDesired(t.Context(), "test.uplink", false); err != nil {
		t.Fatal(err)
	}
	mgr.Registry().Reconcile(t.Context())
	a.syncProviderVM(t.Context(), vm)
	if _, _, ok := a.net.providers.get(vmKey("Lab")); ok {
		t.Fatal("a link whose provider left must be forgotten; the guest stays offline")
	}
}

func TestSyncProviderVMReportsOnlyRetryableFailures(t *testing.T) {
	a, up, _ := newProviderTestApp(t)
	vm := providerVM{name: "Lab", dir: t.TempDir(), provider: testProviderRef, sock: filepath.Join(t.TempDir(), "u.sock"), mac: "52:54:00:12:34:56", netdev: "reimsbridge0"}
	up.err = errors.New("sidecar is backing off")
	if a.syncProviderVM(t.Context(), vm) {
		t.Fatal("a provider that failed to attach must be retried")
	}
	up.err = nil
	unreadable := vm
	unreadable.err = errors.New("legacy channel")
	if !a.syncProviderVM(t.Context(), unreadable) {
		t.Fatal("an unreadable channel needs a cold start, not a retry")
	}
	if !a.syncProviderVM(t.Context(), vm) {
		t.Fatal("a successful attach needs no retry")
	}
}

func TestProviderSyncRetriesFailedPassesWithinItsBudget(t *testing.T) {
	a := &App{}
	noWait := func(attempt int) (time.Duration, bool) { return 0, attempt < 3 }
	passes := 0
	a.net.providers.syncing = true
	a.runProviderSync(func(context.Context) bool { passes++; return true }, noWait)
	if passes != 4 || a.net.providers.syncing {
		t.Fatalf("a pass that keeps failing runs once plus three retries, then stops: passes=%d syncing=%v", passes, a.net.providers.syncing)
	}
	passes = 0
	a.net.providers.syncing = true
	a.runProviderSync(func(context.Context) bool { passes++; return passes < 2 }, noWait)
	if passes != 2 || a.net.providers.syncing {
		t.Fatalf("retries stop once a pass succeeds: passes=%d", passes)
	}
	if d, ok := providerRetryDelay(0); !ok || d != 5*time.Second {
		t.Fatalf("first retry delay = %v %v", d, ok)
	}
	if _, ok := providerRetryDelay(5); ok {
		t.Fatal("the retry schedule must be finite")
	}
}

func TestDescribeProviderNetwork(t *testing.T) {
	a, _, mgr := newProviderTestApp(t)

	stopped := VMNetworkSettings{Ready: true}
	a.describeProviderNetwork(&stopped, "Lab", testProviderRef, true)
	if !stopped.Ready || stopped.Provider != testProviderRef || stopped.ProviderTitle != "SOCKS gateway" || len(stopped.Providers) != 1 {
		t.Fatalf("stopped = %+v", stopped)
	}

	running := VMNetworkSettings{Ready: true, Running: true}
	a.describeProviderNetwork(&running, "Lab", testProviderRef, true)
	if running.Ready {
		t.Fatal("a running VM the provider does not serve is not ready")
	}
	if err := a.attachProviderNetwork(t.Context(), "Lab", testProviderRef, filepath.Join(t.TempDir(), "u.sock"), "52:54:00:12:34:56"); err != nil {
		t.Fatal(err)
	}
	running = VMNetworkSettings{Ready: true, Running: true}
	a.describeProviderNetwork(&running, "Lab", testProviderRef, true)
	if !running.Ready {
		t.Fatal("a running VM the provider serves is ready")
	}

	conflict := VMNetworkSettings{Ready: true}
	a.describeProviderNetwork(&conflict, "Lab", testProviderRef, false)
	if conflict.Ready || len(conflict.Notes) != 1 {
		t.Fatalf("a provider record next to another network must not be ready: %+v", conflict)
	}

	if err := mgr.Registry().SetDesired(t.Context(), "test.uplink", false); err != nil {
		t.Fatal(err)
	}
	mgr.Registry().Reconcile(t.Context())
	missing := VMNetworkSettings{Ready: true}
	a.describeProviderNetwork(&missing, "Lab", testProviderRef, true)
	if missing.Ready || len(missing.Notes) != 1 || !strings.Contains(missing.Notes[0], testProviderRef) {
		t.Fatalf("a missing provider must be reported: %+v", missing)
	}

	nat := VMNetworkSettings{Ready: true}
	a.describeProviderNetwork(&nat, "Lab", "", false)
	if !nat.Ready || nat.Provider != "" || nat.Providers == nil {
		t.Fatalf("a NAT VM keeps its state and still lists providers: %+v", nat)
	}
}

func TestCreateNetworkUplink(t *testing.T) {
	cases := []struct {
		opts    reims.CreateOpts
		uplink  string
		managed bool
	}{
		{reims.CreateOpts{NetworkMode: "bridge", UplinkGUID: "{1111}"}, "{1111}", true},
		{reims.CreateOpts{NetworkMode: "provider", NetworkProvider: testProviderRef, UplinkGUID: "{1111}"}, testProviderRef, true},
		{reims.CreateOpts{NetworkMode: "nat"}, "", false},
		{reims.CreateOpts{NetworkMode: "off"}, "", false},
	}
	for _, tc := range cases {
		uplink, managed := createNetworkUplink(tc.opts)
		if uplink != tc.uplink || managed != tc.managed {
			t.Fatalf("%s: uplink=%q managed=%v", tc.opts.NetworkMode, uplink, managed)
		}
	}
}
