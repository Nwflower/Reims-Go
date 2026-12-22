package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"hash/fnv"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/fastnat"
	"github.com/Nwflower/reims-go/internal/qmp"
)

const (
	defaultFastNATNetdevID = qmp.FastNATIDPrefix + "net0"
	defaultFastNATDeviceID = qmp.FastNATIDPrefix + "dev0"
	staticFastNATNetdevID  = "fastnat_net0"
	staticFastNATDeviceID  = "fastnat_dev0"
	defaultFastNATGuestMAC = "52:54:00:5a:88:02"
)

func cmdVMFastNAT(ctx context.Context, cfg *config.Config, args []string) (retErr error) {
	fs := flag.NewFlagSet("vm fastnat", flag.ContinueOnError)
	driverID := fs.String("driver", "", "Owning driver ID when VM names are ambiguous")
	socketPath := fs.String("socket", "", "AF_UNIX socket path for QEMU -netdev stream (default: auto short path)")
	subnetStr := fs.String("subnet", fastnat.DefaultSubnet, "IPv4 CIDR subnet for guest NAT (e.g. 10.88.0.0/24)")
	mtu := fs.Uint("mtu", fastnat.DefaultMTU, "Guest Ethernet MTU (576..9000)")
	mac := fs.String("mac", defaultFastNATGuestMAC, "Guest virtio-net-pci MAC address")
	hotplug := fs.Bool("hotplug", false, "Hot-plug a secondary virtio-net-pci NIC into a running VM via QMP")
	bus := fs.String("bus", "", "PCIe root port bus ID for --hotplug (required on q35 machines, e.g. rp0)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 1 {
		return errors.New("usage: reims-go vm fastnat [--driver <id>] [--socket <path>] [--subnet <cidr>] [--mtu <n>] [--mac <mac>] [--hotplug] [--bus <id>] [vm-name]")
	}
	vmName := ""
	if fs.NArg() == 1 {
		vmName = strings.TrimSpace(fs.Arg(0))
	}
	if *hotplug && vmName == "" {
		return errors.New("vm fastnat --hotplug requires a <vm-name>")
	}

	prefix, err := netip.ParsePrefix(strings.TrimSpace(*subnetStr))
	if err != nil {
		return fmt.Errorf("invalid --subnet %q: %w", *subnetStr, err)
	}

	sock := strings.TrimSpace(*socketPath)
	if sock == "" {
		sock = defaultFastNATSocketPath(vmName)
	}

	sigCtx, stopSig := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stopSig()

	bridge, err := fastnat.New(sigCtx, fastnat.Config{
		SocketPath: sock,
		Subnet:     prefix,
		MTU:        uint32(*mtu),
		Logger: func(format string, a ...any) {
			fmt.Fprintf(os.Stderr, format+"\n", a...)
		},
	})
	if err != nil {
		return err
	}
	defer func() {
		retErr = errors.Join(retErr, bridge.Close())
	}()

	qemuArgs, err := fastnat.QEMUArgs(staticFastNATNetdevID, staticFastNATDeviceID, *mac, bridge.SocketPath())
	if err != nil {
		return err
	}

	if *hotplug {
		qmpSock, err := resolveFastNATQMPSocket(sigCtx, cfg, *driverID, vmName)
		if err != nil {
			return err
		}
		if err := attachFastNATQMP(sigCtx, qmpSock, qmp.FastNATSpec{
			NetdevID:   defaultFastNATNetdevID,
			DeviceID:   defaultFastNATDeviceID,
			SocketPath: bridge.SocketPath(),
			MAC:        *mac,
			Bus:        *bus,
		}); err != nil {
			return err
		}
		defer func() {
			detachCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			retErr = errors.Join(retErr, detachFastNATQMP(detachCtx, qmpSock))
		}()
		fmt.Printf("fastnat hot-plugged into %s (socket=%s, subnet=%s, mac=%s)\n", vmName, bridge.SocketPath(), prefix.Masked(), *mac)
	} else {
		fmt.Printf("fastnat listening on %s (subnet=%s, mtu=%d)\n", bridge.SocketPath(), prefix.Masked(), *mtu)
		fmt.Printf("QEMU args: %s\n", strings.Join(qemuArgs, " "))
	}
	fmt.Println("Press Ctrl+C to stop.")

	select {
	case <-sigCtx.Done():
	case <-bridge.Done():
	}
	return nil
}

func defaultFastNATSocketPath(vmName string) string {
	key := vmName
	if key == "" {
		key = "default"
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(key))
	return filepath.Join(os.TempDir(), "reims-ctl", fmt.Sprintf("%016x-fastnat.sock", h.Sum64()))
}

func resolveFastNATQMPSocket(ctx context.Context, cfg *config.Config, driverID, vmName string) (string, error) {
	svc, closeSvc, err := openCLILifecycle(cfg)
	if err != nil {
		return "", err
	}
	defer closeSvc()

	_, vm, err := svc.Resolve(ctx, driverID, vmName)
	if err != nil {
		return "", err
	}
	vmDir := strings.TrimSpace(vm.Directory)
	if vmDir == "" {
		vmDir = filepath.Join(cfg.DataRoot, "reims-ctl", "vms", vm.Name)
	}
	candidates := []string{qmp.SocketPath(vmDir)}
	// Also probe the hashed fallback path used when vmDir exceeds Windows's AF_UNIX limit.
	h := fnv.New64a()
	_, _ = h.Write([]byte(strings.ToLower(filepath.Clean(vmDir))))
	candidates = append(candidates, filepath.Join(os.TempDir(), "reims-ctl", fmt.Sprintf("%016x.qmp", h.Sum64())))

	for _, cand := range candidates {
		if _, err := os.Stat(cand); err == nil {
			return cand, nil
		}
	}
	return "", fmt.Errorf("QMP socket not found for running VM %q", vm.Name)
}

func attachFastNATQMP(ctx context.Context, qmpSock string, spec qmp.FastNATSpec) error {
	dialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	q, err := qmp.Dial(dialCtx, "unix", qmpSock)
	if err != nil {
		return fmt.Errorf("connect QMP %s: %w", qmpSock, err)
	}
	defer q.Close()

	// Clean any stale fastnat device left over from an abnormal previous exit.
	_ = qmp.DetachFastNAT(dialCtx, q, spec.NetdevID, spec.DeviceID)
	return qmp.AttachFastNAT(dialCtx, q, spec)
}

func detachFastNATQMP(ctx context.Context, qmpSock string) error {
	q, err := qmp.Dial(ctx, "unix", qmpSock)
	if err != nil {
		return fmt.Errorf("connect QMP for detach: %w", err)
	}
	defer q.Close()
	return qmp.DetachFastNAT(ctx, q, defaultFastNATNetdevID, defaultFastNATDeviceID)
}
