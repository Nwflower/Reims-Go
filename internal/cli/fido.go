package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/qmp"
	"github.com/Nwflower/reims-go/internal/usbredir"
)

func cmdVMFIDO(ctx context.Context, cfg *config.Config, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: reims-go vm fido <list|attach> [options]")
	}
	switch args[0] {
	case "list":
		return cmdVMFIDOList(args[1:])
	case "attach":
		return cmdVMFIDOAttach(ctx, cfg, args[1:])
	default:
		return fmt.Errorf("unknown vm fido subcommand %q (expected list or attach)", args[0])
	}
}

func cmdVMFIDOList(args []string) error {
	fs := flag.NewFlagSet("vm fido list", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	cands, err := usbredir.EnumerateFIDO(nil)
	if err != nil {
		return err
	}
	if len(cands) == 0 {
		fmt.Println("No FIDO2 security keys (HID Usage Page 0xF1D0) detected.")
		return nil
	}
	return printJSON(cands)
}

func cmdVMFIDOAttach(ctx context.Context, cfg *config.Config, args []string) (retErr error) {
	fs := flag.NewFlagSet("vm fido attach", flag.ContinueOnError)
	driverID := fs.String("driver", "", "Owning driver ID when VM names are ambiguous")
	vidStr := fs.String("vid", "", "Optional hex Vendor ID filter (e.g. 0x1050)")
	pidStr := fs.String("pid", "", "Optional hex Product ID filter (e.g. 0x0406)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: reims-go vm fido attach [--driver <id>] [--vid 0x1050 --pid 0x0406] <vm>")
	}
	vmName := fs.Arg(0)

	sigCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	filter, err := parseOptionalUSBFilter(*vidStr, *pidStr)
	if err != nil {
		return err
	}
	qmpSock, resolvedName, err := resolveRunningVMQMP(sigCtx, cfg, *driverID, vmName)
	if err != nil {
		return err
	}
	if err := ensureQMPUSBRedirSupported(sigCtx, qmpSock); err != nil {
		return err
	}

	transport, err := usbredir.OpenFIDO(filter)
	if err != nil {
		return err
	}
	bridge, err := usbredir.StartBridge(transport, func(format string, a ...any) {
		fmt.Fprintf(os.Stderr, "[fido] "+format+"\n", a...)
	})
	if err != nil {
		_ = transport.Close()
		return err
	}
	defer bridge.Close()

	suffix := fmt.Sprintf("%04x_%04x", transport.VendorID(), transport.ProductID())
	chardevID := qmp.FIDOChardevIDPrefix + suffix
	deviceID := qmp.FIDODeviceIDPrefix + suffix

	// Clean up any stale FIDO device/chardev left by a previous interrupted session,
	// including devices from a different security key.
	if staleDevs, staleErr := qmp.HotpluggedFIDODevicesAt(sigCtx, qmpSock); staleErr == nil {
		for _, staleDev := range staleDevs {
			staleCh := qmp.FIDOChardevIDForDevice(staleDev)
			if derr := detachFIDOQuietly(qmpSock, staleCh, staleDev); derr != nil {
				fmt.Fprintf(os.Stderr, "[fido] warning: failed to detach stale device %s: %v\n", staleDev, derr)
			}
		}
	}

	if err := qmpAttachFIDO(sigCtx, qmpSock, chardevID, deviceID, bridge.Port()); err != nil {
		_ = detachFIDOQuietly(qmpSock, chardevID, deviceID)
		return err
	}
	defer func() {
		if derr := detachFIDOQuietly(qmpSock, chardevID, deviceID); derr != nil {
			retErr = errors.Join(retErr, fmt.Errorf("detach FIDO2 device from QEMU: %w", derr))
		}
	}()

	fmt.Fprintf(os.Stderr, "Attached FIDO2 key %04x:%04x (%s) to %s on 127.0.0.1:%d. Press Ctrl+C to detach.\n",
		transport.VendorID(), transport.ProductID(), transport.Product(), resolvedName, bridge.Port())

	select {
	case <-sigCtx.Done():
		fmt.Fprintln(os.Stderr, "Detaching FIDO2 key...")
	case <-bridge.Done():
		fmt.Fprintln(os.Stderr, "FIDO2 usb-redir session ended; detaching...")
	}
	return nil
}

func detachFIDOQuietly(qmpSock, chardevID, deviceID string) error {
	detachCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := qmp.Dial(detachCtx, "unix", qmpSock)
	if err != nil {
		// If the VM already exited, the socket is gone and nothing remains to detach.
		if _, statErr := os.Lstat(qmpSock); os.IsNotExist(statErr) {
			return nil
		}
		return err
	}
	defer conn.Close()
	return conn.DetachUSBRedir(chardevID, deviceID)
}

func parseOptionalUSBFilter(vidStr, pidStr string) (*usbredir.USBID, error) {
	vRaw := strings.TrimSpace(vidStr)
	pRaw := strings.TrimSpace(pidStr)
	if vRaw == "" && pRaw == "" {
		return nil, nil
	}
	if vRaw == "" || pRaw == "" {
		return nil, errors.New("both --vid and --pid must be specified together")
	}
	vid, err := usbredir.ParseHexUint16(vRaw)
	if err != nil {
		return nil, err
	}
	pid, err := usbredir.ParseHexUint16(pRaw)
	if err != nil {
		return nil, err
	}
	return &usbredir.USBID{VendorID: vid, ProductID: pid}, nil
}

func resolveRunningVMQMP(ctx context.Context, cfg *config.Config, driverID, name string) (string, string, error) {
	svc, closeService, err := openCLILifecycle(cfg)
	if err != nil {
		return "", "", err
	}
	defer closeService()

	_, vm, err := svc.Resolve(ctx, driverID, name)
	if err != nil {
		return "", "", err
	}
	if vm.State != "running" {
		return "", "", fmt.Errorf("VM %s is not running (state: %s)", vm.Name, vm.State)
	}
	for _, sock := range qmp.ControlSockets(vm.Directory, vm.Name, os.TempDir()) {
		if _, err := os.Lstat(sock); err == nil {
			return sock, vm.Name, nil
		}
	}
	return "", "", fmt.Errorf("QMP socket not found for VM %s", vm.Name)
}

func ensureQMPUSBRedirSupported(ctx context.Context, qmpSock string) error {
	conn, err := qmp.Dial(ctx, "unix", qmpSock)
	if err != nil {
		return err
	}
	defer conn.Close()

	ok, err := conn.SupportsUSBRedir()
	if err != nil {
		return fmt.Errorf("probe QEMU usb-redir capability: %w", err)
	}
	if !ok {
		return errors.New("the active QEMU runtime does not support usb-redir; update to a newer portable runtime")
	}
	return nil
}

func qmpAttachFIDO(ctx context.Context, qmpSock, chardevID, deviceID string, port int) error {
	conn, err := qmp.Dial(ctx, "unix", qmpSock)
	if err != nil {
		return err
	}
	defer conn.Close()
	return conn.AttachUSBRedir(chardevID, deviceID, port)
}
