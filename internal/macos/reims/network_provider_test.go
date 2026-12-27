package reims

import (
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

func TestValidateCreateAcceptsProviderMode(t *testing.T) {
	has := func(o CreateOpts, code string) bool {
		issues := ValidateCreate(o, host.Report{LogicalCPUs: 16}, i18n.EnUS)
		return slices.ContainsFunc(issues, func(is ValidationIssue) bool { return is.Code == code })
	}
	base := CreateOpts{Name: "Lab", CPUs: 2, NetworkMode: "provider", NetworkProvider: "vendor.proxy/socks"}
	if has(base, "invalid_network_mode") {
		t.Fatal("provider mode must pass")
	}
	base.NetworkMode = "vpn"
	if !has(base, "invalid_network_mode") {
		t.Fatal("an unknown mode must be refused")
	}
}
