package vmuplink

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/macos/reims"
)

func vmDir(t *testing.T, mac string) string {
	t.Helper()
	dir := t.TempDir()
	toml := "[vm]\nname = \"Lab\"\n"
	if mac != "" {
		toml = "[network]\nenabled = false\nmac = \"" + mac + "\"\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "vm.toml"), []byte(toml), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func sealed(t *testing.T, sock string) string {
	t.Helper()
	tokens, err := reims.PacketBridgeUnixTokens("52:54:00:aa:bb:cc", sock)
	if err != nil {
		t.Fatal(err)
	}
	return reims.JoinShellArgs(tokens)
}

func TestCardMACKeepsTheCardAddressOrDerivesAStableOne(t *testing.T) {
	if got, err := CardMAC(vmDir(t, "52:54:00:AB:CD:EF")); err != nil || got != "52:54:00:ab:cd:ef" {
		t.Fatalf("CardMAC = %q, %v", got, err)
	}
	offline := vmDir(t, "")
	first, err := CardMAC(offline)
	if err != nil {
		t.Fatal(err)
	}
	second, _ := CardMAC(offline)
	hw, perr := net.ParseMAC(first)
	if first != second || perr != nil || hw[0]&1 != 0 || hw[0]&2 == 0 {
		t.Fatalf("derived MAC %q must be stable, unicast and local", first)
	}
	if _, err := CardMAC(t.TempDir()); err == nil {
		t.Fatal("a folder without vm.toml has no card")
	}
}

func TestChannelIsAlwaysTheHostDerivedFile(t *testing.T) {
	d := reims.VMDetail{Name: "Lab", Directory: vmDir(t, "52:54:00:12:34:56")}
	want := SocketPath(d, "")
	sock, mac, err := Channel(d, "", false)
	if err != nil || sock != want || mac != "52:54:00:12:34:56" {
		t.Fatalf("cold channel = %q %q %v", sock, mac, err)
	}
	d.ExtraArgs = sealed(t, want)
	sock, mac, err = Channel(d, "", true)
	if err != nil || sock != want || mac != "52:54:00:aa:bb:cc" {
		t.Fatalf("sealed channel = %q %q %v", sock, mac, err)
	}
}

func TestSealedChannelRefusesPathsTheHostDoesNotManage(t *testing.T) {
	d := reims.VMDetail{Name: "Lab", Directory: vmDir(t, "52:54:00:12:34:56")}
	other := reims.VMDetail{Name: "Other", Directory: vmDir(t, "52:54:00:12:34:57")}
	for name, sock := range map[string]string{
		"another VM's channel": SocketPath(other, ""),
		"outside the VM":       filepath.Join(t.TempDir(), "uplink.sock"),
		"traversal":            filepath.ToSlash(d.Directory) + "/../uplink.sock",
		"another file":         filepath.Join(d.Directory, "disk.qcow2"),
	} {
		t.Run(name, func(t *testing.T) {
			d.ExtraArgs = sealed(t, sock)
			_, _, err := Channel(d, "", true)
			var coded *i18n.CodedError
			if !errors.As(err, &coded) || coded.Code != "E_NETWORK_CHANNEL_UNMANAGED" {
				t.Fatalf("Channel(%q) error = %v", sock, err)
			}
		})
	}
	d.ExtraArgs = "-netdev stream,id=reimsbridge0,server=off,addr.type=inet,addr.host=127.0.0.1,addr.port=12363 -device virtio-net-pci,netdev=reimsbridge0,mac=52:54:00:aa:bb:cc"
	if _, _, err := Channel(d, "", true); err == nil {
		t.Fatal("a sealed loopback channel must be refused")
	}
}

func TestDifferentVMsNeverShareAChannel(t *testing.T) {
	tmp := t.TempDir()
	dir := vmDir(t, "")
	long := filepath.Join(t.TempDir(), "a-folder-name-long-enough-to-push-the-socket-path-past-the-unix-limit-of-one-hundred-bytes")
	seen := map[string]bool{}
	for _, d := range []reims.VMDetail{
		{Name: "A", Directory: dir}, {Name: "B", Directory: long}, {Name: "C", Directory: long + "-2"},
	} {
		sock := SocketPath(d, tmp)
		if seen[sock] {
			t.Fatalf("%s shares %s", d.Name, sock)
		}
		seen[sock] = true
	}
}

func TestHasOtherPath(t *testing.T) {
	card, err := reims.PacketBridgeUnixTokens("52:54:00:12:34:56", `D:\vms\Lab\uplink.sock`)
	if err != nil {
		t.Fatal(err)
	}
	mgmt, err := reims.GuestToolsNetworkUnixArgs(`D:\vms\Lab`, `D:\vms\Lab\gt-out.sock`, `D:\vms\Lab\gt-in.sock`)
	if err != nil {
		t.Fatal(err)
	}
	with := func(more ...string) string { return reims.JoinShellArgs(append(append([]string{}, card...), more...)) }
	cases := []struct {
		name  string
		extra string
		want  bool
	}{
		{"nothing", "", false},
		{"main card", with(), false},
		{"management card written by hand", with(mgmt...), true},
		{"device bound to a hand-written netdev", with("-device", "virtio-net-pci,netdev=reimstools-net"), true},
		{"disk device", with("-device", "nvme,id=d0,drive=d0"), false},
		{"no default nic", "-nic none", false},
		{"added NAT card", with("-netdev", "user,id=rgx-abcdefghijklmnop", "-device", "virtio-net-pci,netdev=rgx-abcdefghijklmnop"), true},
		{"custom netdev", "-netdev tap,id=lan0,ifname=tap0 -device e1000,netdev=lan0", true},
		{"duplicate id", "-netdev user,id=reimsbridge0,id=lan0", true},
		{"inline nic", "-nic=user", true},
		{"legacy net", "-net user", true},
		{"dangling", "-netdev", true},
		{"unparsable", "-netdev 'user", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := HasOtherPath(tc.extra); got != tc.want {
				t.Fatalf("HasOtherPath(%q) = %v, want %v", tc.extra, got, tc.want)
			}
		})
	}
}

func TestCommittedKeepsOnlyTheModeIntent(t *testing.T) {
	pending := reims.NetworkRecord{
		Version: 1, Mode: "provider", Provider: "vendor.proxy/socks", SocketPath: "uplink.sock", UplinkGUID: "{1111}", Held: true,
		Pending: true, PreviousMode: "bridge", PreviousNetwork: true, PreviousExtra: "-x", PreviousUplinkGUID: "{2222}", PreviousProvider: "old/p",
	}
	if got := Committed(pending); got != (reims.NetworkRecord{Version: 1, Mode: "provider", Provider: "vendor.proxy/socks"}) {
		t.Fatalf("provider commit = %+v", got)
	}
	pending.Mode = "bridge"
	if got := Committed(pending); got != (reims.NetworkRecord{Version: 1, Mode: "bridge", UplinkGUID: "{1111}", SocketPath: "uplink.sock"}) {
		t.Fatalf("bridge commit = %+v", got)
	}
}

func TestRemoveRecord(t *testing.T) {
	dir := t.TempDir()
	if err := RemoveRecord(dir); err != nil {
		t.Fatal(err)
	}
	if err := reims.SaveNetworkRecord(dir, reims.NetworkRecord{Version: 1, Mode: "provider", Provider: "a.b/c"}); err != nil {
		t.Fatal(err)
	}
	if err := RemoveRecord(dir); err != nil {
		t.Fatal(err)
	}
	if rec, _ := reims.ReadNetworkRecord(dir); rec.Mode != "" {
		t.Fatalf("record stayed: %+v", rec)
	}
}
