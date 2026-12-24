package macosdriver

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/plugin"
)

func providerVMDir(t *testing.T, record *reims.NetworkRecord) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "vm.toml"), []byte("[network]\nenabled = false\nmac = \"52:54:00:12:34:56\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if record != nil {
		if err := reims.SaveNetworkRecord(dir, *record); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestPrepareProviderNetworkAddsTheOnlyCard(t *testing.T) {
	dir := providerVMDir(t, &reims.NetworkRecord{Version: 1, Mode: "provider", Provider: "vendor.proxy/socks"})
	in := plugin.StartIntent{PluginID: "builtin.driver.test"}
	if err := prepareProviderNetwork(t.TempDir(), reims.VMDetail{Name: "Lab", Directory: dir}, &in); err != nil {
		t.Fatal(err)
	}
	if len(in.Args) != 1 || in.Args[0].Key != keyProviderNetwork || !in.Args[0].Builtin {
		t.Fatalf("intent args = %+v", in.Args)
	}
	tokens := strings.Join(in.Args[0].Tokens, " ")
	for _, want := range []string{"id=" + reims.PacketBridgeID, "addr.type=unix", "addr.path=", "mac=52:54:00:12:34:56", "addr=0x3"} {
		if !strings.Contains(tokens, want) {
			t.Fatalf("card %q is missing %q", tokens, want)
		}
	}
	if err := plugin.ValidateArgFragment(in.Args[0]); err != nil {
		t.Fatalf("card is not a valid fragment: %v", err)
	}
	if reims.NetworkMode(false, tokens) != "bridge" {
		t.Fatal("the card must use the bridge's channel shape so suspend and resume treat it alike")
	}
}

func TestPrepareProviderNetworkClearsTheCardInOtherModes(t *testing.T) {
	for name, record := range map[string]*reims.NetworkRecord{
		"no record": nil,
		"bridge":    {Version: 1, Mode: "bridge", UplinkGUID: "{1111}"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := providerVMDir(t, record)
			in := plugin.StartIntent{PluginID: "builtin.driver.test"}
			if err := prepareProviderNetwork("", reims.VMDetail{Name: "Lab", Directory: dir}, &in); err != nil {
				t.Fatal(err)
			}
			if len(in.Args) != 0 || !slices.Contains(in.ClearKeys, keyProviderNetwork) {
				t.Fatalf("intent = %+v", in)
			}
		})
	}
}

func TestPrepareProviderNetworkRefusesWithoutACardAddress(t *testing.T) {
	dir := t.TempDir()
	if err := reims.SaveNetworkRecord(dir, reims.NetworkRecord{Version: 1, Mode: "provider", Provider: "vendor.proxy/socks"}); err != nil {
		t.Fatal(err)
	}
	in := plugin.StartIntent{}
	if err := prepareProviderNetwork("", reims.VMDetail{Name: "Lab", Directory: dir}, &in); err == nil {
		t.Fatal("a provider VM without a MAC must not start with an unknown card")
	}
}

func TestCloneKeepsTheProviderAndNeverEnablesNetworkAfterInstall(t *testing.T) {
	src := providerVMDir(t, &reims.NetworkRecord{Version: 1, Mode: "provider", Provider: "vendor.proxy/socks", SocketPath: `C:\vm\uplink.sock`})
	clone := t.TempDir()
	if err := keepCloneProvider(reims.VMDetail{Directory: src, NetworkMode: "provider"}, clone); err != nil {
		t.Fatal(err)
	}
	got, err := reims.ReadNetworkRecord(clone)
	if err != nil {
		t.Fatal(err)
	}
	if got.Mode != "provider" || got.Provider != "vendor.proxy/socks" || got.SocketPath != "" {
		t.Fatalf("clone record = %+v; it must keep the provider and get its own channel", got)
	}
	if shouldEnableNetworkAfterInstall(reims.VMDetail{Directory: src}) {
		t.Fatal("finishing an install must not turn on the built-in network of a provider VM")
	}
	other := t.TempDir()
	if err := keepCloneProvider(reims.VMDetail{Directory: other, NetworkMode: "nat"}, clone); err != nil {
		t.Fatal(err)
	}
}
