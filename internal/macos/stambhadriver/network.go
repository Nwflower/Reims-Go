package stambhadriver

import (
	"context"
	"crypto/rand"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

// Only IPSW installs provision the guest-side NIC. Recovery still needs its own NAT.
func (d *StambhaDriver) checkUplink(ctx context.Context, profile stambhaProfile) error {
	if profile.BridgeUplink == "" {
		return nil
	}
	if !profile.GuestNet && profile.Restore == nil && profile.RestoreIPSW == "" {
		return errors.New("bridging requires an IPSW-installed ARM VM")
	}
	_, err := vmstart.CheckBridge(ctx, d.BridgeEnabled != nil && d.BridgeEnabled(), profile.BridgeUplink)
	return err
}

// Persist a locally administered address, independent of the host path and chosen adapter.
func (profile *stambhaProfile) ensureBridgeMAC() {
	if profile.BridgeUplink != "" && profile.BridgeMAC == "" {
		mac := make(net.HardwareAddr, 6)
		rand.Read(mac)
		mac[0] = mac[0]&0xfc | 2
		profile.BridgeMAC = mac.String()
	}
}

// Probe the actual runtime before touching the guest. Never silently fall back to NAT.
func (d *StambhaDriver) planBridge(ctx context.Context, profile stambhaProfile, plan stambhaPlan, env []string, qmp string) (*vmstart.BridgeRequest, error) {
	if profile.Restore != nil || profile.BridgeUplink == "" {
		return nil, nil
	}
	if err := d.checkUplink(ctx, profile); err != nil {
		return nil, err
	}
	mac, err := net.ParseMAC(profile.BridgeMAC)
	if err != nil || len(mac) != 6 || mac[0]&3 != 2 {
		return nil, errors.New("invalid ARM bridge MAC address")
	}
	probe, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(probe, plan.Exe, "-netdev", "help")
	host.HideConsole(cmd)
	cmd.Env = env
	output, err := cmd.CombinedOutput()
	if err != nil || !slices.Contains(strings.Fields(string(output)), "stream") {
		return nil, errors.New("ARM runtime lacks QEMU stream networking; select NAT or update the runtime")
	}
	cache, _ := os.UserCacheDir()
	cfg := d.config()
	socket, err := bridgeSocketPath(filepath.Dir(qmp), cfg.TempDir(), cache)
	if err != nil {
		return nil, err
	}
	return &vmstart.BridgeRequest{VMDir: plan.Dir, QEMUPath: plan.Exe, SocketPath: socket, GuestMAC: mac.String(), AdapterGUID: profile.BridgeUplink}, nil
}

// A new endpoint per launch avoids racing the previous worker's listener cleanup.
func bridgeSocketPath(roots ...string) (string, error) {
	name := rand.Text()[:12] + ".net"
	for _, root := range roots {
		if path := filepath.Join(root, name); filepath.IsAbs(root) && len(path) <= 103 {
			return path, nil
		}
	}
	return "", errors.New("no local folder has a short enough path for the ARM bridge socket")
}
