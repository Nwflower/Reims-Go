package app

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/packetbridge"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/pkg/pluginproto"
)

const testProviderRef = "test.uplink/socks"

type nullUplink struct{}

func (nullUplink) Attach(context.Context, pluginproto.NetworkAttachParams) error { return nil }
func (nullUplink) Detach(context.Context, pluginproto.NetworkDetachParams) error { return nil }
func (nullUplink) OwnerPID() int                                                 { return os.Getpid() }

func newProviderTestApp(t *testing.T) (*App, *plugin.Manager) {
	t.Helper()
	a := &App{cfg: &config.Config{DataRoot: t.TempDir(), Locale: i18n.EnUS}}
	mgr, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: a.cfg.DataRoot, HostVersion: "0.3.1"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Close)
	a.pluginMgr = mgr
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
			sc.OnDispose(sc.Registry().AddNetworkProvider(sc.PluginID(), contrib, nullUplink{}))
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	mgr.Registry().Reconcile(t.Context())
	return a, mgr
}

// answerPrompts approves or refuses every host dialog and records them.
func answerPrompts(a *App, approve bool) *[]ConfirmPrompt {
	var seen []ConfirmPrompt
	a.confirm.emit = func(p ConfirmPrompt) {
		seen = append(seen, p)
		go func() { _ = a.ResolveConfirmRequest(p.ID, approve, 0, false) }()
	}
	return &seen
}

func codedError(t *testing.T, err error, code string) {
	t.Helper()
	var coded *i18n.CodedError
	if !errors.As(err, &coded) || coded.Code != code {
		t.Fatalf("error = %v, want %s", err, code)
	}
}

func TestListNetworkProvidersFollowsThePlugin(t *testing.T) {
	a, mgr := newProviderTestApp(t)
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
	_, err := a.uplinks().Require(testProviderRef)
	codedError(t, err, "E_NETWORK_PROVIDER_UNAVAILABLE")
	_, err = a.uplinks().Require("not a ref")
	codedError(t, err, "E_NETWORK_PROVIDER_INVALID")
}

func TestFirstUseOfAProviderNeedsAnExplicitApproval(t *testing.T) {
	a, _ := newProviderTestApp(t)
	// Nobody can be asked: the plugin must not be approved.
	codedError(t, a.uplinks().ConfirmUse(t.Context(), "Lab", testProviderRef), "E_NETWORK_PROVIDER_DECLINED")

	seen := answerPrompts(a, false)
	codedError(t, a.uplinks().ConfirmUse(t.Context(), "Lab", testProviderRef), "E_NETWORK_PROVIDER_DECLINED")
	if len(*seen) != 1 {
		t.Fatalf("prompts = %d", len(*seen))
	}
	p := (*seen)[0]
	if !p.Danger || p.PluginID != "test.uplink" || !strings.Contains(p.Message, "SOCKS gateway") || !strings.Contains(p.Message, "offline") {
		t.Fatalf("prompt must name the plugin and say a failure leaves the VM offline: %+v", p)
	}

	answerPrompts(a, true)
	if err := a.uplinks().ConfirmUse(t.Context(), "Lab", testProviderRef); err != nil {
		t.Fatal(err)
	}

	cancelled, cancel := context.WithCancel(t.Context())
	a.confirm.emit = func(ConfirmPrompt) { cancel() }
	codedError(t, a.uplinks().ConfirmUse(cancelled, "Lab", testProviderRef), "E_NETWORK_PROVIDER_DECLINED")
}

func TestCreateRefusedPluginLeavesNothing(t *testing.T) {
	a, _ := newProviderTestApp(t)
	answerPrompts(a, false)
	err := a.prepareCreateNetwork(t.Context(), nil, reims.CreateOpts{Name: "Lab", NetworkMode: "provider", NetworkProvider: testProviderRef})
	codedError(t, err, "E_NETWORK_PROVIDER_DECLINED")
}

// configClient is a reims-ctl stand-in that keeps one VM's configuration.
type configClient struct {
	detail reims.VMDetail
	setErr error
	sets   int
}

func (c *configClient) List(context.Context) ([]reims.VMListItem, error) { return nil, nil }
func (c *configClient) Show(context.Context, string) (reims.VMDetail, error) {
	return c.detail, nil
}
func (c *configClient) CommandText(context.Context, string) (string, error) {
	return "qemu-system-x86_64 -m 4096", nil
}
func (c *configClient) Set(_ context.Context, opts reims.SetOpts, _, _ io.Writer) error {
	c.sets++
	if c.setErr != nil && c.sets == 1 {
		return c.setErr
	}
	c.detail.Network, c.detail.ExtraArgs = *opts.Network, *opts.ExtraArgs
	return nil
}

func stoppedVM(t *testing.T) *configClient {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "vm.toml"), []byte("[network]\nenabled = true\nmac = \"52:54:00:12:34:56\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return &configClient{detail: reims.VMDetail{Name: "Lab", Directory: dir, Network: true, NetworkMode: "nat"}}
}

func TestApplyProviderToAStoppedVM(t *testing.T) {
	a, _ := newProviderTestApp(t)
	c := stoppedVM(t)
	if err := a.applyPacketNetwork(t.Context(), c, c.detail, "provider", packetbridge.Adapter{}, testProviderRef, reims.NetworkRecord{}); err != nil {
		t.Fatal(err)
	}
	record, err := reims.ReadNetworkRecord(c.detail.Directory)
	if err != nil {
		t.Fatal(err)
	}
	if record != (reims.NetworkRecord{Version: 1, Mode: "provider", Provider: testProviderRef}) || c.detail.Network {
		t.Fatalf("record = %+v, built-in network = %v", record, c.detail.Network)
	}
}

func TestProviderConfigFailureRestoresThePreviousNetwork(t *testing.T) {
	a, _ := newProviderTestApp(t)
	c := stoppedVM(t)
	c.setErr = errors.New("reims-ctl failed")
	err := a.applyPacketNetwork(t.Context(), c, c.detail, "provider", packetbridge.Adapter{}, testProviderRef, reims.NetworkRecord{})
	codedError(t, err, "E_NETWORK_SWITCH_ROLLED_BACK")
	record, rerr := reims.ReadNetworkRecord(c.detail.Directory)
	if rerr != nil || record.Mode != "" || !c.detail.Network {
		t.Fatalf("record = %+v, %v; network = %v", record, rerr, c.detail.Network)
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
