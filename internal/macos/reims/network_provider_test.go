package reims

import (
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
)

func TestEffectiveNetworkModeProvider(t *testing.T) {
	provider := NetworkRecord{Version: 1, Mode: "provider", Provider: "vendor.proxy/socks"}
	channel := "-netdev stream,id=reimsbridge0,server=off,addr.type=unix,addr.path=uplink.sock,reconnect-ms=1000 -device virtio-net-pci,netdev=reimsbridge0,id=net0,mac=52:54:00:12:34:56,addr=0x3"
	cases := []struct {
		name    string
		enabled bool
		extra   string
		record  NetworkRecord
		want    string
	}{
		{"stopped before first start", false, "", provider, "provider"},
		{"running channel", false, channel, provider, "provider"},
		{"bridge record keeps bridge", false, channel, NetworkRecord{Version: 1, Mode: "bridge", SocketPath: "uplink.sock"}, "bridge"},
		{"built-in network enabled again", true, "", provider, "nat"},
		{"built-in network next to the channel", true, channel, provider, "custom"},
		{"corrupt record", false, "", NetworkRecord{Mode: "provider", Corrupt: true, Pending: true}, "off"},
		{"custom topology", false, "-netdev user,id=net0 -device e1000,netdev=net0", provider, "custom"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := EffectiveNetworkMode(tc.enabled, tc.extra, tc.record); got != tc.want {
				t.Fatalf("EffectiveNetworkMode = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestNetworkRecordCommittedKeepsOnlyTheModeIntent(t *testing.T) {
	pending := NetworkRecord{
		Version: 1, Mode: "provider", Provider: "vendor.proxy/socks", SocketPath: "uplink.sock", UplinkGUID: "{1111}",
		Pending: true, PreviousMode: "bridge", PreviousNetwork: true, PreviousExtra: "-x", PreviousUplinkGUID: "{2222}", PreviousProvider: "old/p",
	}
	want := NetworkRecord{Version: 1, Mode: "provider", Provider: "vendor.proxy/socks", SocketPath: "uplink.sock"}
	if got := pending.Committed(); got != want {
		t.Fatalf("provider commit = %+v", got)
	}
	pending.Mode = "bridge"
	want = NetworkRecord{Version: 1, Mode: "bridge", UplinkGUID: "{1111}", SocketPath: "uplink.sock"}
	if got := pending.Committed(); got != want {
		t.Fatalf("bridge commit = %+v", got)
	}
}

func TestProviderMACKeepsTheCardAddressOrDerivesAStableOne(t *testing.T) {
	withMAC := t.TempDir()
	if err := os.WriteFile(filepath.Join(withMAC, "vm.toml"), []byte("[network]\nenabled = false\nmac = \"52:54:00:AB:CD:EF\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := ProviderMAC(withMAC); err != nil || got != "52:54:00:ab:cd:ef" {
		t.Fatalf("ProviderMAC = %q, %v", got, err)
	}
	offline := t.TempDir()
	if err := os.WriteFile(filepath.Join(offline, "vm.toml"), []byte("[vm]\nname = \"Lab\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	first, err := ProviderMAC(offline)
	if err != nil {
		t.Fatal(err)
	}
	second, _ := ProviderMAC(offline)
	hw, perr := net.ParseMAC(first)
	if first != second || perr != nil || hw[0]&1 != 0 || hw[0]&2 == 0 || first == managementNICMAC(offline) {
		t.Fatalf("derived MAC %q must be stable, unicast, local and differ from the management card", first)
	}
	if _, err := ProviderMAC(t.TempDir()); err == nil {
		t.Fatal("a folder without vm.toml has no card")
	}
}

func TestProviderChannelUsesTheSealedOrTheRecordedFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "vm.toml"), []byte("[network]\nenabled = false\nmac = \"52:54:00:12:34:56\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	d := VMDetail{Name: "Lab", Directory: dir}
	sock, mac, err := ProviderChannel(d, NetworkRecord{SocketPath: "D:/vms/Lab/uplink.sock"}, "", false)
	if err != nil || sock != filepath.Clean(filepath.FromSlash("D:/vms/Lab/uplink.sock")) || mac != "52:54:00:12:34:56" {
		t.Fatalf("cold channel = %q %q %v", sock, mac, err)
	}
	tokens, err := PacketBridgeUnixTokens("52:54:00:aa:bb:cc", `D:\vms\Lab\uplink.sock`)
	if err != nil {
		t.Fatal(err)
	}
	d.ExtraArgs = JoinShellArgs(tokens)
	sock, mac, err = ProviderChannel(d, NetworkRecord{SocketPath: "other.sock"}, "", true)
	if err != nil || sock != filepath.Clean(filepath.FromSlash("D:/vms/Lab/uplink.sock")) || mac != "52:54:00:aa:bb:cc" {
		t.Fatalf("sealed channel = %q %q %v", sock, mac, err)
	}
	d.ExtraArgs = "-netdev stream,id=reimsbridge0,server=off,addr.type=inet,addr.host=127.0.0.1,addr.port=12363 -device virtio-net-pci,netdev=reimsbridge0,mac=52:54:00:aa:bb:cc"
	if _, _, err := ProviderChannel(d, NetworkRecord{}, "", true); err == nil {
		t.Fatal("a sealed loopback channel must be refused")
	}
}

func TestHasOtherNetworkPath(t *testing.T) {
	card, err := PacketBridgeUnixTokens("52:54:00:12:34:56", `D:\vms\Lab\uplink.sock`)
	if err != nil {
		t.Fatal(err)
	}
	extraNAT := ExtraDevice{ID: "rgx-abcdefghijklmnop", Kind: "nat", Value: "192.168.77.0/24"}.args()
	mgmt, err := GuestToolsNetworkUnixArgs(`D:\vms\Lab`, `D:\vms\Lab\gt-out.sock`, `D:\vms\Lab\gt-in.sock`)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name  string
		extra string
		want  bool
	}{
		{"nothing", "", false},
		{"main card", JoinShellArgs(card), false},
		{"management card written by hand", JoinShellArgs(append(append([]string{}, card...), mgmt...)), true},
		{"device bound to a hand-written netdev", JoinShellArgs(append(append([]string{}, card...), "-device", "virtio-net-pci,netdev=reimstools-net")), true},
		{"disk device", JoinShellArgs(append(append([]string{}, card...), "-device", "nvme,id=d0,drive=d0")), false},
		{"no default nic", "-nic none", false},
		{"added NAT card", JoinShellArgs(append(append([]string{}, card...), extraNAT...)), true},
		{"custom netdev", "-netdev tap,id=lan0,ifname=tap0 -device e1000,netdev=lan0", true},
		{"inline nic", "-nic=user", true},
		{"legacy net", "-net user", true},
		{"dangling", "-netdev", true},
		{"unparsable", "-netdev 'user", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := HasOtherNetworkPath(tc.extra); got != tc.want {
				t.Fatalf("HasOtherNetworkPath(%q) = %v, want %v", tc.extra, got, tc.want)
			}
		})
	}
}

func TestProviderRecordRoundTrip(t *testing.T) {
	dir := t.TempDir()
	in := NetworkRecord{Version: 1, Mode: "provider", Provider: "vendor.proxy/socks", SocketPath: "uplink.sock"}
	if err := SaveNetworkRecord(dir, in); err != nil {
		t.Fatal(err)
	}
	out, err := ReadNetworkRecord(dir)
	if err != nil || out != in {
		t.Fatalf("read back %+v, %v", out, err)
	}
}

func TestValidateCreateRequiresANetworkProvider(t *testing.T) {
	has := func(o CreateOpts, code string) bool {
		issues := ValidateCreate(o, host.Report{LogicalCPUs: 16}, i18n.EnUS)
		return slices.ContainsFunc(issues, func(is ValidationIssue) bool { return is.Code == code })
	}
	base := CreateOpts{Name: "Lab", CPUs: 2, NetworkMode: "provider"}
	if !has(base, "network_provider_required") {
		t.Fatal("provider mode without a provider must be refused")
	}
	base.NetworkProvider = "vendor.proxy/socks"
	if has(base, "network_provider_required") || has(base, "invalid_network_mode") {
		t.Fatal("provider mode with a provider must pass")
	}
	base.NetworkMode = "vpn"
	if !has(base, "invalid_network_mode") {
		t.Fatal("an unknown mode must be refused")
	}
}
