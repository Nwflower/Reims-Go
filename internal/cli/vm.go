package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/corectl"
	"github.com/Nwflower/reims-go/internal/dataroot"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/lifecycle"
	vmsvc "github.com/Nwflower/reims-go/internal/service/vm"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

// Only absence permits a legacy handoff. A rejection or ambiguous delivery
// must never replay the same operation through a second transport.
func forwardCore(ctx context.Context, call func(*corectl.Client) error, legacy func() (bool, error)) (bool, error) {
	if os.Getenv("REIMS_GO_FIRST_RUN") == "1" {
		return false, nil
	}
	client, err := corectl.Discover(ctx, InstanceID)
	if errors.Is(err, corectl.ErrNotRunning) {
		return legacy()
	}
	if err != nil {
		return false, err
	}
	defer client.Close()
	allowForeground(client.Info.PID)
	return true, call(client)
}

func ForwardVMClose(name string, root ...string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	sent, err := forwardCore(ctx, func(c *corectl.Client) error {
		var dir string
		if len(root) > 0 {
			dir = root[0]
		}
		if err := dataroot.CheckDesktopRoot(c.Info.DataRoot, dir); err != nil {
			return err
		}
		return c.CloseVM(ctx, name)
	}, func() (bool, error) {
		return legacyHandoff(WindowArgs{CloseVM: name}.Args())
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	return sent && err == nil
}

// TakeoverOrForward leaves a live legacy desktop in charge after either
// refusal or failure. If it vanished, the final Core startup arbitration
// still has to claim the legacy mutex before opening the data folder.
func TakeoverOrForward(legacyPID uint32, launch WindowArgs, takeover func(uint32, []string, func() uint32) (bool, error), report func(error)) (bool, error) {
	if os.Getenv("REIMS_GO_FIRST_RUN") == "1" {
		return false, nil
	}
	relaunch := launch
	relaunch.TakeoverRelaunch = true
	taken, err := takeover(legacyPID, relaunch.Args(), DesktopWindowPID)
	if taken {
		return true, nil
	}
	if err != nil {
		report(err)
	}
	if legacyPID == 0 {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return ForwardSecondInstance(ctx, launch.Args())
}

// ForwardSecondInstance reports whether an existing desktop handled args.
func ForwardSecondInstance(ctx context.Context, args []string) (bool, error) {
	return forwardSecond(ctx, args, func() (bool, error) { return legacyHandoff(args) })
}

func forwardSecond(ctx context.Context, args []string, legacy func() (bool, error)) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return forwardCore(ctx, func(c *corectl.Client) error {
		w, ok := ParseWindowArgs(args)
		if !ok {
			return errors.New("invalid desktop launch arguments")
		}
		if w.StartVM != "" || w.ResumeVM != "" || w.CloseVM != "" || w.DataRoot != "" {
			if err := dataroot.CheckDesktopRoot(c.Info.DataRoot, w.DataRoot); err != nil {
				return err
			}
			w.DataRoot = c.Info.DataRoot
			args = w.Args()
		}
		wd, err := os.Getwd()
		if err != nil {
			return err
		}
		return c.SecondInstance(ctx, corectl.SecondInstance{Args: args, WorkingDirectory: wd})
	}, legacy)
}

func DesktopWindowPID() uint32 {
	pid, _ := desktopOwner(context.Background())
	return pid
}

// Only an explicit absence permits a stateful command to run locally.
func desktopOwner(ctx context.Context) (uint32, error) {
	if os.Getenv("REIMS_GO_FIRST_RUN") == "1" {
		return 0, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	c, err := corectl.Discover(ctx, InstanceID)
	if errors.Is(err, corectl.ErrNotRunning) {
		return windowPID(findWindow()), nil
	}
	if err != nil {
		return 0, err
	}
	defer c.Close()
	return c.Info.PID, nil
}

func vmQuery(args []string) bool {
	switch args[0] {
	case "list":
		return true
	case "migrate":
		return vmMigrateQuery(args[1:])
	case "autoinstall":
		if len(args) > 1 {
			return autoInstallQuery(args[1])
		}
	}
	return false
}

func vmMutation(args []string) bool {
	// native-handoff owns its shared-to-exclusive transition.
	return args[0] != "native-handoff" && !vmQuery(args)
}

func cmdVM(cfg *config.Config, loc i18n.Locale, args []string, viaWindow bool) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: reims-go vm <list|create|import|set|start|fyrun-probe|migrate|native-handoff|watch-install|stop|suspend|resume|discard-suspend|delete|eject|type|resize|compact|provision|autoinstall>")
	}
	ctx := context.Background()
	if vmMutation(args) {
		release, err := config.AcquireVMMutation(cfg.DataRoot, "cli vm "+args[0])
		if err != nil {
			return err
		}
		defer release()
	}

	switch args[0] {
	case "fyrun-probe":
		return probeMacOSFyRun(ctx, cfg, loc, args[1:])
	case "migrate":
		return cmdVMMigrate(ctx, cfg, loc, args[1:])
	case "provision":
		return cmdVMMacOSProvision(ctx, cfg, loc, args[1:])
	case "autoinstall":
		return cmdVMAutoInstall(cfg, loc, args[1:])
	case "list":
		vms, err := listReadOnlyVMs(ctx, cfg)
		if len(vms) == 0 {
			if err != nil {
				return err
			}
			fmt.Println(i18n.T(loc, "vm.empty"))
			return nil
		}
		return errors.Join(printJSON(vms), err)
	case "create":
		return vmCreate(ctx, cfg, loc, args[1:], viaWindow)
	case "import":
		return vmImport(cfg, args[1:])
	case "set":
		return vmSet(ctx, cfg, args[1:])
	case "start":
		driverID, name, wait, headless, err := parseVMStartArgs(args)
		if err != nil {
			return err
		}
		return startVMWithWait(ctx, cfg, driverID, name, viaWindow, wait, headless)
	case "native-handoff":
		return vmNativeHandoff(ctx, cfg, args[1:])
	case "watch-install":
		driverID, name, headless, err := parseVMWatchInstallArgs(args)
		if err != nil {
			return err
		}
		return watchInstallVM(ctx, cfg, driverID, name, headless)
	case "stop":
		fs := flag.NewFlagSet("vm stop", flag.ContinueOnError)
		driverID := fs.String("driver", "", "Owning driver ID when VM names are ambiguous")
		force := fs.Bool("force", false, "Force stop without waiting for guest shutdown")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 1 {
			return errors.New("usage: reims-go vm stop [--driver <id>] [--force] <name>")
		}
		return stopVM(ctx, cfg, *driverID, fs.Arg(0), *force)
	case "suspend":
		driverID, name, err := parseVMTarget(args)
		if err != nil {
			return err
		}
		return suspendVM(ctx, cfg, driverID, name)
	case "resume":
		driverID, name, headless, err := parseVMResumeArgs(args)
		if err != nil {
			return err
		}
		return resumeVM(ctx, cfg, driverID, name, viaWindow, headless)
	case "discard-suspend":
		driverID, name, err := parseVMTarget(args)
		if err != nil {
			return err
		}
		return discardSuspendVM(ctx, cfg, driverID, name)
	case "delete":
		fs := flag.NewFlagSet("vm delete", flag.ContinueOnError)
		driverID := fs.String("driver", "", "Owning driver ID when VM names are ambiguous")
		keepFiles := fs.Bool("keep-files", false, "Delete registration but keep VM files")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return fmt.Errorf("usage: reims-go vm delete [--driver <id>] [--keep-files] <name>")
		}
		return deleteVM(ctx, cfg, *driverID, fs.Arg(0), *keepFiles)
	case "eject":
		driverID, name, err := parseVMTarget(args)
		if err != nil {
			return err
		}
		return actionVM(ctx, cfg, driverID, name, "eject", nil)
	case "type":
		return typeMacOSVM(ctx, cfg, loc, args)
	case "resize":
		fs := flag.NewFlagSet("vm resize", flag.ContinueOnError)
		driverID := fs.String("driver", "", "Owning driver ID when VM names are ambiguous")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() < 2 {
			return fmt.Errorf("usage: reims-go vm resize [--driver <id>] <name> <size>  (e.g. 256G or +64G)")
		}
		res, err := resizeVM(ctx, cfg, *driverID, fs.Arg(0), fs.Arg(1))
		if err != nil {
			return err
		}
		fmt.Println(i18n.T(loc, "vm.resize.done", fs.Arg(0), float64(res.OldVirtualBytes)/float64(1<<30), float64(res.NewVirtualBytes)/float64(1<<30), res.GuestExpandCmd))
		return nil
	case "compact":
		driverID, name, err := parseVMTarget(args)
		if err != nil {
			return err
		}
		res, err := compactVM(ctx, cfg, driverID, name)
		if err != nil {
			return err
		}
		fmt.Println(i18n.T(loc, "vm.compact.done", name, float64(res.BeforeBytes)/float64(1<<30), float64(res.AfterBytes)/float64(1<<30), float64(res.ReclaimedBytes)/float64(1<<30)))
		return nil
	default:
		return fmt.Errorf("unknown vm subcommand %q", strings.Join(args, " "))
	}
}

// parseVMTarget parses "<subcommand> [--driver <id>] <name>".
func parseVMTarget(args []string) (driverID, name string, err error) {
	fs := flag.NewFlagSet("vm "+args[0], flag.ContinueOnError)
	fs.StringVar(&driverID, "driver", "", "Owning driver ID when VM names are ambiguous")
	if err := fs.Parse(args[1:]); err != nil {
		return "", "", err
	}
	if fs.NArg() < 1 {
		return "", "", fmt.Errorf("usage: reims-go vm %s [--driver <id>] <name>", args[0])
	}
	return driverID, fs.Arg(0), nil
}

// parseVMStartArgs parses "start [--driver <id>] [--wait] [--headless] <name>".
func parseVMStartArgs(args []string) (driverID, name string, wait, headless bool, err error) {
	fs := flag.NewFlagSet("vm start", flag.ContinueOnError)
	fs.StringVar(&driverID, "driver", "", "Owning driver ID when VM names are ambiguous")
	fs.BoolVar(&wait, "wait", false, "Wait until installation and automatic restarts open the first VM window")
	fs.BoolVar(&headless, "headless", false, "Start without opening a VM display window for this run")
	if err := fs.Parse(args[1:]); err != nil {
		return "", "", false, false, err
	}
	if fs.NArg() < 1 {
		return "", "", false, false, fmt.Errorf("usage: reims-go vm start [--driver <id>] [--wait] [--headless] <name>")
	}
	return driverID, fs.Arg(0), wait, headless, nil
}

// parseVMWatchInstallArgs parses "watch-install [--driver <id>] [--headless] <name>".
func parseVMWatchInstallArgs(args []string) (driverID, name string, headless bool, err error) {
	fs := flag.NewFlagSet("vm watch-install", flag.ContinueOnError)
	fs.StringVar(&driverID, "driver", "", "Owning driver ID when VM names are ambiguous")
	fs.BoolVar(&headless, "headless", false, "Keep follow-up install restarts headless")
	if err := fs.Parse(args[1:]); err != nil {
		return "", "", false, err
	}
	if fs.NArg() < 1 {
		return "", "", false, fmt.Errorf("usage: reims-go vm watch-install [--driver <id>] [--headless] <name>")
	}
	return driverID, fs.Arg(0), headless, nil
}

// parseVMResumeArgs parses "resume [--driver <id>] [--headless] <name>".
func parseVMResumeArgs(args []string) (driverID, name string, headless bool, err error) {
	fs := flag.NewFlagSet("vm resume", flag.ContinueOnError)
	fs.StringVar(&driverID, "driver", "", "Owning driver ID when VM names are ambiguous")
	fs.BoolVar(&headless, "headless", false, "Resume without opening a VM display window for this run")
	if err := fs.Parse(args[1:]); err != nil {
		return "", "", false, err
	}
	if fs.NArg() < 1 {
		return "", "", false, fmt.Errorf("usage: reims-go vm resume [--driver <id>] [--headless] <name>")
	}
	return driverID, fs.Arg(0), headless, nil
}

func vmCreate(ctx context.Context, cfg *config.Config, loc i18n.Locale, args []string, viaWindow bool) error {
	fs := flag.NewFlagSet("vm create", flag.ContinueOnError)
	driverID := fs.String("driver", defaultCreateDriver(), "Guest VM driver ID")
	ipsw := fs.String("ipsw", "", "Local Apple macOS restore image (Apple Virtualization only)")
	dir := fs.String("dir", "", "Custom VM directory")
	cpus := fs.Int("cpus", 8, "vCPU count")
	mem := fs.String("memory", "16G", "RAM size (e.g. 8G, 16G)")
	diskSize := fs.String("disk-size", "128G", "New disk size (e.g. 128G)")
	disk := fs.String("disk", "", "Existing disk image or Windows raw partition path")
	gpu := fs.String("gpu", "auto", "GPU selector or Vulkan ICD JSON path")
	start := fs.Bool("start", false, "Start VM immediately after creation")
	var extraOpts optFlagList
	fs.Var(&extraOpts, "opt", "Driver-specific option as key=value (repeatable)")
	macFlags := registerMacOSCreateFlags(fs, loc)
	wait := fs.Bool("wait", false, "With --start, wait until installation and automatic restarts open the first VM window")
	restoreIPSW := fs.String("restore-ipsw", "", "Create a Stambha VM by preparing an ARM macOS IPSW")
	developmentRestore := fs.Bool("development-restore", false, "Use experimental Stambha IPSW development restore (no Apple FDR provisioning)")
	stambhaFlags := registerStambhaVMFlags(fs, disk)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("usage: reims-go vm create [flags] <name>")
	}
	if *wait && !*start {
		return fmt.Errorf("--wait requires --start")
	}
	name := fs.Arg(0)
	stambhaOpts := collectStambhaVMFlags(fs, stambhaFlags)
	headlessCreate := false
	if *driverID != driver.BuiltinStambhaDriverID {
		if displayVal, ok := stambhaOpts["display"].(bool); ok {
			headlessCreate = !displayVal
			delete(stambhaOpts, "display")
		}
	}
	if strings.TrimSpace(*restoreIPSW) != "" {
		stambhaOpts["restore_ipsw"] = *restoreIPSW
	}
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "development-restore" {
			stambhaOpts["development_restore"] = *developmentRestore
		}
	})
	if len(stambhaOpts) > 0 && *driverID != driver.BuiltinStambhaDriverID {
		return fmt.Errorf("Stambha VM flags require --driver %s", driver.BuiltinStambhaDriverID)
	}
	if *developmentRestore && strings.TrimSpace(*restoreIPSW) == "" {
		return fmt.Errorf("--development-restore requires --restore-ipsw")
	}
	if *ipsw != "" && !isAppleCreateDriver(*driverID) {
		return fmt.Errorf("--ipsw is only supported by the Apple Virtualization driver")
	}
	if isAppleCreateDriver(*driverID) {
		if headlessCreate {
			return fmt.Errorf("--headless is not supported by the %s driver", *driverID)
		}
		if len(extraOpts.entries) > 0 {
			return fmt.Errorf("--opt is not supported by the %s driver; use its dedicated flags instead", *driverID)
		}
		return createAppleVM(ctx, cfg, *driverID, name, *dir, *ipsw, *cpus, *mem, *diskSize, *start, fs)
	}
	if headlessCreate && !*start {
		return fmt.Errorf("--headless requires --start")
	}
	if headlessCreate && !driverSupportsHeadless(*driverID) {
		return fmt.Errorf("headless mode is not supported by driver %q", driver.CanonicalDriverID(*driverID))
	}
	// Route non-reims guest drivers through the plugin Driver Router (§5.3, §10).
	if strings.TrimSpace(*driverID) != "" && *driverID != driver.BuiltinReimsMacOSDriverID {
		mgr, router, err := openCLIPluginManager(cfg, false)
		if err != nil {
			return err
		}
		closed := false
		closeMgr := func() {
			if !closed {
				closed = true
				mgr.Close()
			}
		}
		defer closeMgr()
		drv, err := router.DriverByID(*driverID)
		if err != nil {
			return err
		}
		if strings.TrimSpace(*macFlags.defaults) != "" {
			return fmt.Errorf("--defaults is only supported by the %s driver", driver.BuiltinReimsMacOSDriverID)
		}
		if strings.TrimSpace(*macFlags.diskMode) != "" || strings.TrimSpace(*macFlags.diskCache) != "" {
			return fmt.Errorf("--disk-mode and --disk-cache are only supported by the %s driver", driver.BuiltinReimsMacOSDriverID)
		}
		if drv.ID() != driver.BuiltinStambhaDriverID && drv.ID() != driver.BuiltinFyRunArm64DriverID && strings.TrimSpace(*disk) != "" {
			return fmt.Errorf("--disk is not supported by the %s driver", drv.ID())
		}
		req := driver.CreateRequest{
			DriverID: drv.ID(),
			Name:     name,
			Dir:      *dir,
			Options: map[string]any{
				"cpus":      *cpus,
				"memory":    *mem,
				"disk_size": *diskSize,
			},
		}
		if drv.ID() == driver.BuiltinFyRunArm64DriverID {
			if strings.TrimSpace(*disk) != "" {
				delete(req.Options, "disk_size")
				req.Options["disk"] = *disk
			}
		}
		if drv.ID() == driver.BuiltinStambhaDriverID {
			delete(req.Options, "disk_size")
			req.Options["gpu"] = *gpu
			req.Options["raw_disk"] = *disk
			for key, value := range stambhaOpts {
				req.Options[key] = value
			}
		}
		explicitTop := map[string]bool{}
		fs.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "cpus":
				explicitTop["cpus"] = true
			case "memory":
				explicitTop["memory"] = true
			case "disk-size":
				explicitTop["disk_size"] = true
			case "gpu":
				explicitTop["gpu"] = true
			case "disk", "raw-disk":
				if drv.ID() == driver.BuiltinFyRunArm64DriverID {
					explicitTop["disk"] = true
				} else {
					explicitTop["raw_disk"] = true
				}
			default:
				if sf, ok := stambhaFlags[f.Name]; ok {
					explicitTop[sf.option] = true
				}
			}
		})
		if err := mergeOptFlags(req.Options, explicitTop, &extraOpts); err != nil {
			return err
		}
		_, supervised := drv.(driver.InstallSupervisor)
		var lc *lifecycle.Service
		if *start && !supervised {
			lc = lifecycle.New(mgr.Registry(), router, nil)
		}
		createCtx := ctx
		if headlessCreate {
			createCtx = vmstart.WithHeadless(createCtx)
		}
		_, err = vmsvc.CreateWithDriver(createCtx, mgr.Registry(), router, lc, req, vmsvc.CreateOptions{
			Stdout: os.Stdout,
			Stderr: os.Stderr,
			Start:  *start && !supervised,
		})
		if err == nil && *start && supervised {
			id := drv.ID()
			closeMgr()
			return startVMWithWait(ctx, cfg, id, name, viaWindow, *wait, headlessCreate)
		}
		return err
	}
	if len(extraOpts.entries) > 0 {
		return fmt.Errorf("--opt is not supported by the %s driver; use its dedicated flags instead", driver.BuiltinReimsMacOSDriverID)
	}
	return createMacOSVM(ctx, cfg, loc, macFlags.options(fs, name, *dir, *cpus, *mem, *diskSize, *disk, *gpu), *start, *wait, headlessCreate, viaWindow)
}

func vmSet(ctx context.Context, cfg *config.Config, args []string) error {
	fs := flag.NewFlagSet("vm set", flag.ContinueOnError)
	driverID := fs.String("driver", "", "Owning driver ID when VM names are ambiguous")
	cpus := fs.Int("cpus", 0, "vCPU count")
	mem := fs.String("memory", "", "RAM size")
	diskCache := fs.String("disk-cache", "", "Disk I/O cache mode (default, writeback, none, unsafe)")
	gpu := fs.String("gpu", "", "GPU selector or Vulkan ICD JSON")
	res := fs.String("resolution", "", "Window resolution WIDTHxHEIGHT")
	audioBackend := fs.String("audio-backend", "", "Audio backend (auto, dsound, none, wav)")
	guestLang := fs.String("guest-lang", "", "macOS boot/recovery language prev-lang:kbd")
	nestedVirt := fs.Bool("nested-virt", false, "Enable nested virtualization on the next cold start (macOS only)")
	var extraOpts optFlagList
	fs.Var(&extraOpts, "opt", "Driver-specific option as key=value (repeatable)")
	stambhaFlags := registerStambhaVMFlags(fs, nil)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("usage: reims-go vm set [--driver <id>] [flags] <name>")
	}
	changes := collectStambhaVMFlags(fs, stambhaFlags)
	if len(changes) > 0 && *driverID != driver.BuiltinStambhaDriverID {
		return fmt.Errorf("Stambha VM flags require --driver %s", driver.BuiltinStambhaDriverID)
	}
	if *cpus != 0 {
		changes["cpus"] = *cpus
	}
	if *mem != "" {
		changes["memory"] = *mem
	}
	if *diskCache != "" {
		changes["disk_cache"] = *diskCache
	}
	if *gpu != "" {
		changes["gpu"] = *gpu
	}
	if *res != "" {
		changes["resolution"] = *res
	}
	if *audioBackend != "" {
		changes["audio_backend"] = *audioBackend
	}
	if *guestLang != "" {
		changes["guest_lang"] = *guestLang
	}
	explicitTop := map[string]bool{}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "cpus":
			explicitTop["cpus"] = true
		case "memory":
			explicitTop["memory"] = true
		case "disk-cache":
			explicitTop["disk_cache"] = true
		case "gpu":
			explicitTop["gpu"] = true
		case "resolution":
			explicitTop["resolution"] = true
		case "audio-backend":
			explicitTop["audio_backend"] = true
		case "guest-lang":
			explicitTop["guest_lang"] = true
		case "nested-virt":
			changes["nested_virt"] = *nestedVirt
			explicitTop["nested_virt"] = true
		default:
			if sf, ok := stambhaFlags[f.Name]; ok {
				explicitTop[sf.option] = true
			}
		}
	})
	if len(extraOpts.entries) > 0 && strings.TrimSpace(*driverID) != "" && !driverSupportsOptFlag(*driverID) {
		return fmt.Errorf("--opt is not supported by the %s driver; use its dedicated flags instead", driver.CanonicalDriverID(strings.TrimSpace(*driverID)))
	}
	if err := mergeOptFlags(changes, explicitTop, &extraOpts); err != nil {
		return err
	}
	return setVM(ctx, cfg, *driverID, fs.Arg(0), changes, len(extraOpts.entries) > 0)
}

func driverSupportsHeadless(driverID string) bool {
	canon := driver.CanonicalDriverID(strings.TrimSpace(driverID))
	return canon == "" || canon == driver.BuiltinReimsMacOSDriverID || canon == driver.BuiltinStambhaDriverID || canon == driver.BuiltinFyRunArm64DriverID
}

func driverSupportsOptFlag(driverID string) bool {
	canon := driver.CanonicalDriverID(strings.TrimSpace(driverID))
	return canon != driver.BuiltinReimsMacOSDriverID && !isAppleCreateDriver(canon)
}

type stambhaVMFlag struct {
	option string
	value  func() any
}

// Keep create and set symmetric; an explicitly empty uplink returns to NAT.
func registerStambhaVMFlags(fs *flag.FlagSet, disk *string) map[string]stambhaVMFlag {
	uplink := fs.String("bridge-uplink", "", "ARM IPSW VM: Npcap adapter GUID (empty for NAT)")
	boot := fs.String("boot-volume", "", "Stambha boot folder containing EFI/stela/stela.cfg")
	usb := fs.String("usb-image", "", "Stambha RAW boot image")
	bus := fs.String("media-bus", "", "Stambha RAW boot image bus (usb or nvme)")
	sharedDisk := disk != nil
	if !sharedDisk {
		disk = fs.String("disk", "", "Stambha writable RAW or QCOW2 virtual disk")
	}
	fs.StringVar(disk, "raw-disk", "", "Alias for --disk")
	accelerator := fs.String("accelerator", "", "Stambha accelerator (whpx or tcg)")
	hosted := fs.Bool("hosted-gpu", true, "Use Reims vGPU for a Stambha VM")
	headless := fs.Bool("headless", false, "Run without a display window (Stambha persistent setting, or one-shot with --start)")
	args := fs.String("stela-args", "", "Additional Stambha options for a boot folder")
	flags := map[string]stambhaVMFlag{
		"bridge-uplink": {"bridge_uplink", func() any { return *uplink }},
		"boot-volume":   {"boot_volume", func() any { return *boot }},
		"usb-image":     {"usb_image", func() any { return *usb }},
		"media-bus":     {"media_bus", func() any { return *bus }},
		"disk":          {"raw_disk", func() any { return *disk }},
		"raw-disk":      {"raw_disk", func() any { return *disk }},
		"accelerator":   {"accelerator", func() any { return *accelerator }},
		"hosted-gpu":    {"hosted_gpu", func() any { return *hosted }},
		"headless":      {"display", func() any { return !*headless }},
		"stela-args":    {"stela_args", func() any { return *args }},
	}
	if sharedDisk {
		delete(flags, "disk")
	}
	return flags
}

func collectStambhaVMFlags(fs *flag.FlagSet, declared map[string]stambhaVMFlag) map[string]any {
	options := make(map[string]any)
	fs.Visit(func(f *flag.Flag) {
		if spec, ok := declared[f.Name]; ok {
			options[spec.option] = spec.value()
		}
	})
	return options
}

func vmNativeHandoff(ctx context.Context, cfg *config.Config, args []string) error {
	const owner = "cli vm native-handoff"
	release, err := config.AcquireVMMutation(cfg.DataRoot, owner)
	if err != nil {
		return err
	}
	defer release()
	fs := flag.NewFlagSet("vm native-handoff", flag.ContinueOnError)
	agentExe := fs.String("agent-exe", "", "path to reims-native-agent executable")
	vmmExe := fs.String("vmm-exe", "", "path to fyrun executable")
	vmmSHA := fs.String("vmm-sha256", "", "optional 64-hex SHA-256 of fyrun")
	vmName := fs.String("vm-name", "", "VM name")
	vmDir := fs.String("vm-dir", "", "VM working directory")
	configPath := fs.String("config", "", "path to fyrun.json")
	exitHotkey := fs.String("exit-hotkey", "Ctrl+Shift+F12", "native exit menu hotkey")
	if err := fs.Parse(args); err != nil {
		return err
	}
	svc, closeService, err := openCLILifecycle(cfg)
	if err != nil {
		return err
	}
	defer closeService()
	handoffSvc := vmsvc.NewNativeHandoffService(nil, svc)
	var cleanupErr error
	err = handoffSvc.HandoffToNativeAgent(ctx, vmsvc.NativeHandoffRequest{
		DataRoot:   cfg.DataRoot,
		AgentExe:   *agentExe,
		VMName:     *vmName,
		VMDir:      *vmDir,
		VMMExe:     *vmmExe,
		VMMSHA256:  *vmmSHA,
		ConfigPath: *configPath,
		ExitHotkey: *exitHotkey,
		FreezeNewStarts: func() (func(), error) {
			// Never drain our own reader. ExecuteHandoff re-enumerates all VMs
			// under the exclusive freeze before it can issue a proof.
			release()
			limit, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			thaw, err := config.FreezeVMAdmission(limit, cfg.DataRoot, owner)
			if err != nil {
				return nil, err
			}
			return func() { cleanupErr = thaw() }, nil
		},
		CommitShellQuit: func() error {
			return nil
		},
	})
	return errors.Join(err, cleanupErr)
}

func createMacOSVMFyRun(ctx context.Context, cfg *config.Config, loc i18n.Locale, in macOSCreateOptions, startAfterCreate, waitAfterStart, headlessStart, viaWindow bool) error {
	var rep host.Report
	if strings.EqualFold(strings.TrimSpace(in.Defaults), "recommended") {
		rep = host.Inspect(cfg.DataRoot)
	}
	opts, err := resolveMacOSCreateOpts(in, rep, loc, true, false)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(opts)
	optMap := map[string]any{}
	if err == nil {
		err = json.Unmarshal(raw, &optMap)
	}
	if err != nil {
		return err
	}
	mgr, router, err := openCLIPluginManager(cfg, false)
	if err != nil {
		return err
	}
	defer mgr.Close()
	drv, err := router.DriverByID(driver.BuiltinReimsMacOSDriverID)
	if err != nil {
		return err
	}
	if err := drv.Create(ctx, driver.CreateRequest{DriverID: drv.ID(), Name: opts.Name, Dir: opts.Dir, Options: optMap}, os.Stdout, os.Stderr); err != nil {
		return err
	}
	mgr.Close()
	if startAfterCreate {
		if err := startVMWithWait(ctx, cfg, driver.BuiltinReimsMacOSDriverID, in.Name, viaWindow, waitAfterStart, headlessStart); err != nil {
			return err
		}
	}
	fmt.Printf("\n%s\n%s\n%s\n%s\n", i18n.T(loc, "vm.install_guide.title"), i18n.T(loc, "vm.install_guide.step1"), i18n.T(loc, "vm.install_guide.step2"), i18n.T(loc, "vm.install_guide.step3", in.Name))
	return nil
}
