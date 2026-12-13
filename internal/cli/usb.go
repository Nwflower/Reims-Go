package cli

import (
	"context"
	"flag"
	"fmt"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/qmp"
	"github.com/Nwflower/reims-go/internal/usb"
)

// cmdUSB gives this computer's USB devices to a running VM, or takes them back.
// It runs the same session processes the window does, so a device given from
// here stays with the VM after the command returns.
func cmdUSB(cfg *config.Config, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: reims-go usb <list|attach|detach|repair>")
	}
	switch args[0] {
	case "list":
		return cmdUSBList(cfg, args[1:])
	case "attach":
		return cmdUSBAttach(cfg, args[1:])
	case "detach":
		return cmdUSBDetach(cfg, args[1:])
	case "repair":
		return cmdUSBRepair(cfg, args[1:])
	default:
		return fmt.Errorf("usage: reims-go usb <list|attach|detach|repair>")
	}
}

// usbResolve finds the VM a usb command works on.
func usbResolve(ctx context.Context, cfg *config.Config, driverID, name string) (driver.VMInfo, func(), error) {
	svc, closeService, err := openCLILifecycle(cfg)
	if err != nil {
		return driver.VMInfo{}, nil, err
	}
	_, info, err := svc.Resolve(ctx, driverID, name)
	if err != nil {
		closeService()
		return driver.VMInfo{}, nil, err
	}
	if info.Directory == "" {
		closeService()
		return driver.VMInfo{}, nil, fmt.Errorf("usb: %s has no folder", name)
	}
	return info, closeService, nil
}

// usbQMPPath is the VM's QMP socket, as the window finds it.
func usbQMPPath(cfg *config.Config, info driver.VMInfo) string {
	return qmp.SocketPathForVM(info.Directory, info.Name, cfg.TempDir())
}

// cmdUSBList prints the host's devices and which of them this VM has.
func cmdUSBList(cfg *config.Config, args []string) error {
	fs := flag.NewFlagSet("usb list", flag.ContinueOnError)
	driverID := fs.String("driver", "", "Owning driver ID when VM names are ambiguous")
	asJSON := fs.Bool("json", false, "Output JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("usage: reims-go usb list [--driver <id>] [--json] <name>")
	}
	ctx := context.Background()
	info, closeService, err := usbResolve(ctx, cfg, *driverID, fs.Arg(0))
	if err != nil {
		return err
	}
	defer closeService()
	view := usb.Inspect(ctx, info.Directory, usbQMPPath(cfg, info), info.State == "running")
	if *asJSON {
		return printJSON(view)
	}
	if !view.Supported {
		fmt.Printf("This computer cannot give a device to a VM (%s).\n", view.SupportedReason)
	}
	if !view.Running {
		fmt.Printf("%s is not running: start it before a device can be given.\n", info.Name)
	}
	if len(view.Devices) == 0 {
		fmt.Println("No USB devices are plugged in.")
		return nil
	}
	for _, d := range view.Devices {
		given := "-"
		if d.Port >= 0 {
			given = fmt.Sprintf("port %d", d.Port)
		}
		note := d.DefaultMode
		if !d.Offered {
			note = "not offered: " + d.Device.NotOfferedCode()
		}
		fmt.Printf("%-58s  %-28s  %-8s  %s\n", d.Device.InstanceID, clip(d.Device.Name, 28), note, given)
	}
	return nil
}

// cmdUSBAttach gives one device to the running VM.
func cmdUSBAttach(cfg *config.Config, args []string) error {
	fs := flag.NewFlagSet("usb attach", flag.ContinueOnError)
	driverID := fs.String("driver", "", "Owning driver ID when VM names are ambiguous")
	device := fs.String("device", "", "Windows instance ID of the device, as usb list prints it")
	mode := fs.String("as", "", "How to give it: usb (as itself) or disk (its disk served to the guest)")
	readOnly := fs.Bool("read-only", false, "Give a disk without allowing writes")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 || *device == "" {
		return fmt.Errorf("usage: reims-go usb attach [--driver <id>] --device <instance-id> [--as usb|disk] [--read-only] <name>")
	}
	if *mode != "" && *mode != usb.ModeUSB && *mode != usb.ModeDisk {
		return fmt.Errorf("usb: --as takes usb or disk, not %q", *mode)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	info, closeService, err := usbResolve(ctx, cfg, *driverID, fs.Arg(0))
	if err != nil {
		return err
	}
	defer closeService()
	if info.State != "running" {
		return fmt.Errorf("usb: %s is not running", info.Name)
	}
	opts, err := usb.Prepare(ctx, usb.AttachOptions{
		VMDir:    info.Directory,
		VMPaths:  []string{info.DiskPath},
		QMPPath:  usbQMPPath(cfg, info),
		Device:   *device,
		Mode:     *mode,
		ReadOnly: *readOnly,
	})
	if err != nil {
		return err
	}
	if err := usb.Spawn(usb.SessionKind(opts.Mode), opts); err != nil {
		usb.ReleaseClaim(opts.VMDir, opts.Port)
		return err
	}
	fmt.Printf("Giving the device to %s on port %d (%s).\n", info.Name, opts.Port, opts.Mode)
	return nil
}

// cmdUSBDetach asks the session that has a device to give it back.
func cmdUSBDetach(cfg *config.Config, args []string) error {
	fs := flag.NewFlagSet("usb detach", flag.ContinueOnError)
	driverID := fs.String("driver", "", "Owning driver ID when VM names are ambiguous")
	device := fs.String("device", "", "Windows instance ID of the device")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 || *device == "" {
		return fmt.Errorf("usage: reims-go usb detach [--driver <id>] --device <instance-id> <name>")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	info, closeService, err := usbResolve(ctx, cfg, *driverID, fs.Arg(0))
	if err != nil {
		return err
	}
	defer closeService()
	if err := usb.Stop(info.Directory, *device); err != nil {
		return err
	}
	fmt.Printf("Giving the device back to Windows...\n")
	return nil
}

// cmdUSBRepair puts back what a session that was ended by force left behind.
func cmdUSBRepair(cfg *config.Config, args []string) error {
	fs := flag.NewFlagSet("usb repair", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := usb.RepairElevated(ctx); err != nil {
		return err
	}
	fmt.Println("Repair finished.")
	return nil
}

// clip shortens a name to fit one column, counting runes so that a device name
// Windows wrote in Chinese is not cut in half.
func clip(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	if n < 2 {
		return string(runes[:n])
	}
	return string(runes[:n-1]) + "…"
}
