package stambhadriver

import (
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

// AF_UNIX limits bytes rather than characters, including for non-ASCII data roots.
func TestARMNetworkSocketFallback(t *testing.T) {
	root := filepath.Clean(os.TempDir())
	root = filepath.VolumeName(root) + string(filepath.Separator)
	long := filepath.Join(root, strings.Repeat("虚拟机", 13))
	first, err := bridgeSocketPath(long, "relative", root)
	if err != nil || filepath.Dir(first) != root || len(first) > 103 {
		t.Fatalf("bad fallback %q: %v", first, err)
	}
	if second, err := bridgeSocketPath(root); err != nil || second == first {
		t.Fatalf("reused endpoint %q: %v", second, err)
	}
	if _, err := bridgeSocketPath(long); err == nil {
		t.Fatal("accepted oversized endpoint")
	}
}

// A restore must never expose the installer on the LAN, even with a saved uplink.
func TestARMNetworkLaunch(t *testing.T) {
	bridge := &vmstart.BridgeRequest{VMDir: "vm dir", GuestMAC: "02:00:00:00:00:01", SocketPath: `C:\vm dir\a,b.net`}
	for _, test := range []struct {
		name    string
		profile stambhaProfile
		bridge  *vmstart.BridgeRequest
		backend string
	}{
		{"manual", stambhaProfile{}, nil, ""},
		{"legacy", stambhaProfile{GuestNet: true}, nil, "user"},
		{"restore", stambhaProfile{Restore: &stambhaInstall{}, BridgeUplink: "pin"}, bridge, "user"},
		{"installed", stambhaProfile{GuestNet: true, BridgeUplink: "pin"}, bridge, "stream"},
	} {
		t.Run(test.name, func(t *testing.T) {
			args := rewriteStambhaArgs(nil, test.profile, "", false, "", test.bridge)
			line := strings.Join(args, " ")
			if test.backend == "" {
				if slices.Contains(args, "-netdev") {
					t.Fatal(line)
				}
				return
			}
			if strings.Count(line, "-netdev ") != 1 || !strings.Contains(line, "-netdev "+test.backend+",id=stela-net") || strings.Count(line, "virtio-net-pci") != 1 {
				t.Fatal(line)
			}
			if test.backend == "stream" {
				if !strings.Contains(line, "addr.path=C:/vm dir/a,,b.net,") || !strings.Contains(line, "mac="+bridge.GuestMAC) || !slices.Contains(args, filepath.Join(bridge.VMDir, "qemu.pid")) {
					t.Fatal(line)
				}
			} else if strings.Contains(line, "-pidfile") || strings.Contains(line, "stream,") {
				t.Fatal(line)
			}
		})
	}
}

// A disabled plugin must not prevent reverting to NAT or changing unrelated settings.
func TestARMNetworkProfileRoundTrip(t *testing.T) {
	cfg := config.Config{DataRoot: t.TempDir()}
	drv := NewStambhaDriver(func() config.Config { return cfg }, driver.ConsoleFrameImages{})
	dir, err := drv.directory("arm")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	profile := stambhaProfile{GuestNet: true, CPUs: 8, MemoryMiB: 16384, BridgeUplink: "saved", Disk: filepath.Join(dir, "system.raw"), USBImage: filepath.Join(dir, "usb.img")}
	for _, path := range []string{profile.Disk, profile.USBImage} {
		if err := os.WriteFile(path, []byte("test"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	profile.ensureBridgeMAC()
	if mac, err := net.ParseMAC(profile.BridgeMAC); err != nil || len(mac) != 6 || mac[0]&3 != 2 {
		t.Fatal("invalid generated MAC")
	}
	if err := driver.WriteVMRecord(dir, stambhaProfileName, profile); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := drv.Set(ctx, driver.SetRequest{Name: "arm", Changes: map[string]any{"cpus": 4}}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := drv.Set(ctx, driver.SetRequest{Name: "arm", Changes: map[string]any{"bridge_uplink": "other"}}, io.Discard, io.Discard); err == nil {
		t.Fatal("saved disabled bridge")
	}
	stored, err := readStambhaProfile(dir)
	if err != nil || stored.CPUs != 4 || stored.BridgeUplink != "saved" || stored.BridgeMAC != profile.BridgeMAC {
		t.Fatalf("profile changed unexpectedly: %+v %v", stored, err)
	}
	if err := drv.Set(ctx, driver.SetRequest{Name: "arm", Changes: map[string]any{"bridge_uplink": ""}}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	stored, err = readStambhaProfile(dir)
	if err != nil || !stored.GuestNet || stored.BridgeUplink != "" || stored.BridgeMAC != profile.BridgeMAC {
		t.Fatalf("NAT recovery: %+v %v", stored, err)
	}
}
