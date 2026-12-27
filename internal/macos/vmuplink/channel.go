// Package vmuplink holds the host's rules for a macOS VM whose only network is
// a plugin uplink: which channel file the host manages, which card address the
// guest gets and which configurations would give the guest a second path.
package vmuplink

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/macos/reims"
)

// SocketPath is the channel file the host manages for the VM.
func SocketPath(d reims.VMDetail, tmpDir string) string {
	return driver.UplinkSocketPath(d.Directory, tmpDir, d.Name)
}

func fail(key string, cause error) error {
	return i18n.NewCodedError(i18n.EnUS, "E_NETWORK_"+strings.ToUpper(key), "network.err."+key, nil, cause)
}

// Channel returns the channel file and card address of a VM in provider mode.
// A sealed VM (running or suspended) takes the address from its arguments, and
// its channel argument must name the managed file. A configuration with another
// network path is refused either way.
func Channel(d reims.VMDetail, tmpDir string, sealed bool) (sock, mac string, err error) {
	if strings.TrimSpace(d.Directory) == "" {
		return "", "", fail("directory_missing", nil)
	}
	if HasOtherPath(d.ExtraArgs) {
		return "", "", fail("provider_conflict", nil)
	}
	sock = SocketPath(d, tmpDir)
	if !sealed {
		mac, err = CardMAC(d.Directory)
		return sock, mac, err
	}
	if err := reims.RequireUnixNetworkTransports(d.ExtraArgs); err != nil {
		return "", "", err
	}
	saved := strings.TrimSpace(reims.PacketBridgeSocket(d.ExtraArgs))
	if saved == "" {
		return "", "", fail("packet_pending", nil)
	}
	if !driver.SameSocketPath(saved, sock) {
		return "", "", fail("channel_unmanaged", nil)
	}
	mac, err = reims.SavedBridgeMAC(d.ExtraArgs)
	return sock, mac, err
}

// CardMAC is the card address of a VM in provider mode: the one in vm.toml, or
// a stable local address derived from its folder when the VM was created
// without a network and has none yet.
func CardMAC(vmDir string) (string, error) {
	doc, err := reims.ReadVMToml(vmDir)
	if err != nil {
		return "", fail("args_mac_missing", err)
	}
	if _, ok := doc.NetworkMAC(); ok {
		return reims.ReadVMNetworkMAC(vmDir)
	}
	sum := sha256.Sum256([]byte("uplink:" + strings.ToLower(filepath.Clean(vmDir))))
	return fmt.Sprintf("02:%02x:%02x:%02x:%02x:%02x", sum[0], sum[1], sum[2], sum[3], sum[4]), nil
}

// HasOtherPath reports whether extra gives the guest a network other than the
// main card, such as an added NAT card, a custom netdev or a device bound to
// one. A VM whose only uplink is a plugin must have none. Guest Tools' IDs get
// no exception: the host never attaches its management card in provider mode
// and strips it when switching, so one here was written by hand.
func HasOtherPath(extra string) bool {
	args, err := reims.ShellArgs(extra)
	if err != nil {
		return true
	}
	for i := 0; i < len(args); i++ {
		option, value, inline := strings.Cut(args[i], "=")
		if option != "-netdev" && option != "-nic" && option != "-net" && option != "-device" {
			continue
		}
		if !inline {
			if i+1 >= len(args) {
				return true
			}
			i++
			value = args[i]
		}
		switch option {
		case "-nic", "-net":
			if value != "none" {
				return true
			}
		case "-netdev":
			if ids := fieldValues(value, "id"); len(ids) != 1 || ids[0] != reims.PacketBridgeID {
				return true
			}
		default:
			for _, netdev := range fieldValues(value, "netdev") {
				if netdev != reims.PacketBridgeID {
					return true
				}
			}
		}
	}
	return false
}

// fieldValues returns every value of key in a QEMU option list, where ",,"
// escapes a comma.
func fieldValues(option, key string) []string {
	var out []string
	for _, field := range strings.Split(strings.ReplaceAll(option, ",,", "\x00"), ",") {
		if value, ok := strings.CutPrefix(field, key+"="); ok {
			out = append(out, value)
		}
	}
	return out
}

// Committed keeps a record's intent and drops its transaction fields. A
// provider record never stores a socket path: the host derives it.
func Committed(r reims.NetworkRecord) reims.NetworkRecord {
	out := reims.NetworkRecord{Version: 1, Mode: r.Mode}
	switch r.Mode {
	case "bridge":
		out.SocketPath, out.UplinkGUID = r.SocketPath, r.UplinkGUID
	case "provider":
		out.Provider = r.Provider
	}
	return out
}

// RemoveRecord deletes the VM's network record. A missing record is fine.
func RemoveRecord(dir string) error {
	if strings.TrimSpace(dir) == "" {
		return nil
	}
	err := os.Remove(filepath.Join(dir, reims.NetworkRecordFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
