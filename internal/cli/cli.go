package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/datamigrate"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/driver/reims"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/installer"
	"github.com/Nwflower/reims-go/internal/opencore"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/qmp"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	"github.com/Nwflower/reims-go/internal/version"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

// Package cli is reims-go's command-line mode. The single reims-go.exe opens
// the desktop window when started without a command and runs this package
// when given one (see main.go); both share the internal/ packages.

// Main runs one command and returns the process exit code.
func Main(args []string) int {
	i18n.SetDetailRedactor(reims.RedactText)
	loc, err := run(args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %s\n", i18n.FormatCLIError(loc, err))
		return 1
	}
	return 0
}

// IsCommand reports whether args ask for command-line mode rather than the
// desktop window: anything except no arguments or the window's own flags.
func IsCommand(args []string) bool {
	_, isWindow := ParseWindowArgs(args)
	return !isWindow
}

func run(args []string) (i18n.Locale, error) {
	fs := flag.NewFlagSet("reims-go", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	langFlag := fs.String("lang", "", "UI/CLI language: auto | zh-CN | en-US | <BCP-47> | en-XA")
	dataRootFlag := fs.String("data-root", "", "Override reims-go data root directory")
	helpFlag := fs.Bool("help", false, "Show CLI usage")
	hFlag := fs.Bool("h", false, "Show CLI usage")
	if err := fs.Parse(args); err != nil {
		return i18n.Detect(), err
	}

	cfgPath := ""
	if *dataRootFlag != "" {
		cfgPath = filepath.Join(*dataRootFlag, "reims-go.json")
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return i18n.Detect(), err
	}
	if *dataRootFlag != "" {
		cfg.DataRoot = *dataRootFlag
	}
	// Same data-folder upgrade the GUI runs on startup.
	if _, err := datamigrate.Run(cfg.DataRoot, version.Version); err != nil {
		fmt.Fprintln(os.Stderr, "warning:", err)
	}
	// Load enabled static language packs from <DataRoot>/plugins before resolving
	// effective locale so "auto" and custom --lang tags (e.g. ja-JP, zh-TW) work in CLI.
	plugin.LoadStaticLocalePacks(cfg.DataRoot)

	if *langFlag != "" {
		cfg.Locale = i18n.ParsePreference(*langFlag)
	}
	loc := i18n.EffectiveLocale(cfg.Locale)
	cfg.Locale = loc

	rest := fs.Args()
	if len(rest) == 0 || *helpFlag || *hFlag {
		printUsage(loc)
		return loc, nil
	}

	switch rest[0] {
	case "doctor":
		return loc, cmdDoctor(cfg, loc, rest[1:])
	case "runtime":
		return loc, cmdRuntime(cfg, loc, rest[1:])
	case "vm":
		return loc, cmdVM(cfg, loc, rest[1:], *dataRootFlag == "")
	case "installer":
		return loc, cmdInstaller(cfg, loc, rest[1:])
	case "plugin":
		return loc, cmdPlugin(cfg, loc, rest[1:])
	case "version", "-v", "--version":
		fmt.Printf("reims-go %s\n", version.Version)
		return loc, nil
	case "help", "-h", "--help":
		printUsage(loc)
		return loc, nil
	default:
		return loc, fmt.Errorf("unknown command %q", rest[0])
	}
}

func printUsage(loc i18n.Locale) {
	fmt.Println(i18n.T(loc, "cli.usage.header"))
	fmt.Println("\n" + i18n.T(loc, "cli.usage.section_usage"))
	fmt.Println(i18n.T(loc, "cli.usage.line_gui"))
	fmt.Println(i18n.T(loc, "cli.usage.line_cmd"))
	fmt.Println("\n" + i18n.T(loc, "cli.usage.ps_hint"))
	fmt.Println("\n" + i18n.T(loc, "cli.usage.section_commands"))
	for _, k := range []string{
		"cli.usage.cmd_doctor",
		"cli.usage.cmd_rt_avail",
		"cli.usage.cmd_rt_fetch",
		"cli.usage.cmd_rt_install",
		"cli.usage.cmd_rt_list",
		"cli.usage.cmd_rt_use",
		"cli.usage.cmd_rt_remove",
		"cli.usage.cmd_vm_list",
		"cli.usage.cmd_vm_create",
		"cli.usage.cmd_vm_set",
		"cli.usage.cmd_vm_resize",
		"cli.usage.cmd_vm_compact",
		"cli.usage.cmd_vm_start",
		"cli.usage.cmd_vm_stop",
		"cli.usage.cmd_vm_suspend",
		"cli.usage.cmd_vm_resume",
		"cli.usage.cmd_vm_discard_suspend",
		"cli.usage.cmd_vm_type",
		"cli.usage.cmd_inst_list",
		"cli.usage.cmd_inst_dl",
		"cli.usage.cmd_inst_cached",
		"cli.usage.cmd_inst_del",
		"cli.usage.cmd_plugin",
		"cli.usage.cmd_version",
	} {
		fmt.Println(i18n.T(loc, k))
	}
}

func cmdDoctor(cfg *config.Config, loc i18n.Locale, args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "Output JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	rep := host.Inspect(cfg.DataRoot)
	active, _ := rt.ResolveActive(cfg)

	if *asJSON {
		payload := map[string]any{
			"host":    rep,
			"config":  cfg,
			"runtime": active,
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(payload)
	}

	fmt.Printf("=== %s ===\n", i18n.T(loc, "doctor.title"))
	fmt.Printf("%-36s: %s/%s\n", i18n.T(loc, "doctor.os"), rep.OS, rep.Arch)
	fmt.Printf("%-36s: %dC / %dT\n", i18n.T(loc, "doctor.cpu"), rep.PhysicalCores, rep.LogicalCPUs)
	if rep.HasHybridCores {
		fmt.Printf("%-36s: %s\n", i18n.T(loc, "doctor.pcores"), i18n.T(loc, "doctor.pcores.detail", rep.PCoreCount, rep.PCoreMaskHex, rep.PCoreLogicalCPUs))
		fmt.Printf("%-36s: %s\n", i18n.T(loc, "doctor.ecores"), i18n.T(loc, "doctor.ecores.detail", rep.ECoreCount, rep.ECoreLogicalCPUs))
	}
	if rep.TotalRAMGB > 0 {
		fmt.Printf("%-36s: %s\n", i18n.T(loc, "doctor.ram"), i18n.T(loc, "doctor.ram.detail", rep.TotalRAMGB, rep.AvailRAMGB))
	}
	if rep.FreeDiskGB > 0 {
		fmt.Printf("%-36s: %.1f GB (%s)\n", i18n.T(loc, "doctor.disk"), rep.FreeDiskGB, rep.DataRoot)
	}

	whpxKey := "doctor.whpx.unsupported"
	switch rep.WHPX {
	case host.WHPXReady:
		whpxKey = "doctor.whpx.ok"
	case host.WHPXNoHypervisor:
		whpxKey = "doctor.whpx.no_hv"
	case host.WHPXMissing:
		whpxKey = "doctor.whpx.missing"
	}
	fmt.Printf("%-36s: %s\n", i18n.T(loc, "doctor.whpx"), i18n.T(loc, whpxKey))

	if len(rep.GPUs) == 0 {
		fmt.Printf("%-36s: %s\n", i18n.T(loc, "doctor.gpu"), i18n.T(loc, "doctor.gpu.none"))
	} else {
		fmt.Printf("%s:\n", i18n.T(loc, "doctor.gpu"))
		for _, g := range rep.GPUs {
			tags := []string{}
			if rep.RecommendedGPU != nil && sameGPU(rep.RecommendedGPU, &g) {
				tags = append(tags, i18n.T(loc, "doctor.gpu.recommended"))
			}
			if g.Compat != "" {
				tags = append(tags, i18n.T(loc, "doctor.gpu.compat."+string(g.Compat)))
			}
			tagStr := ""
			if len(tags) > 0 {
				tagStr = " [" + strings.Join(tags, " | ") + "]"
			}
			meta := []string{}
			if g.VendorID != "" && g.DeviceID != "" {
				meta = append(meta, g.VendorID+":"+g.DeviceID)
			}
			if g.VulkanVersion != "" {
				meta = append(meta, "Vulkan "+g.VulkanVersion)
			}
			if g.DriverVersion != "" {
				meta = append(meta, "drv "+g.DriverVersion)
			}
			metaStr := ""
			if len(meta) > 0 {
				metaStr = " (" + strings.Join(meta, ", ") + ")"
			}
			fmt.Printf("  - [%s] %s%s%s\n", g.Kind, g.Name, metaStr, tagStr)
			if g.VulkanICD != "" {
				fmt.Printf("      ICD: %s\n", g.VulkanICD)
			}
			if note := formatGPUCompatNote(loc, g); note != "" {
				fmt.Printf("      ! %s\n", note)
			}
		}
	}

	if active == nil {
		fmt.Printf("%-36s: %s\n", i18n.T(loc, "doctor.runtime"), i18n.T(loc, "doctor.runtime.none"))
	} else {
		fmt.Printf("%-36s: %s\n", i18n.T(loc, "doctor.runtime"), i18n.T(loc, "doctor.runtime.active", active.Commit, active.Dir))
	}
	if len(rep.DeepBackingChains) > 0 {
		fmt.Printf("%s:\n", i18n.T(loc, "doctor.cow_chain"))
		for _, c := range rep.DeepBackingChains {
			if c.Broken {
				fmt.Printf("  ! %s\n", i18n.T(loc, "doctor.cow_chain.broken", c.VMName, c.Depth, c.Path))
			} else {
				fmt.Printf("  ! %s\n", i18n.T(loc, "doctor.cow_chain.item", c.VMName, c.Depth, host.BackingChainWarnDepth))
			}
		}
	}
	return nil
}

func sameGPU(a, b *host.GPUInfo) bool {
	if a == nil || b == nil {
		return false
	}
	if a.VendorID != "" && a.DeviceID != "" && b.VendorID != "" && b.DeviceID != "" {
		return a.VendorID == b.VendorID && a.DeviceID == b.DeviceID
	}
	return a.VulkanICD != "" && a.VulkanICD == b.VulkanICD && a.Name == b.Name
}

func formatGPUCompatNote(loc i18n.Locale, g host.GPUInfo) string {
	switch g.CompatCode {
	case "amd_legacy_win_driver":
		return i18n.T(loc, "doctor.gpu.warn.amd_legacy", g.CompatDetail)
	case "amd_rdna2_device_lost":
		return i18n.T(loc, "doctor.gpu.warn.amd_rdna2", g.CompatDetail)
	case "vulkan_too_old":
		return i18n.T(loc, "doctor.gpu.err.vulkan_too_old", g.CompatDetail)
	case "vulkan_missing_extensions":
		return i18n.T(loc, "doctor.gpu.err.missing_ext", g.CompatDetail)
	case "vulkan_cpu":
		return i18n.T(loc, "doctor.gpu.err.vulkan_cpu")
	default:
		return ""
	}
}

func cmdRuntime(cfg *config.Config, loc i18n.Locale, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: reims-go runtime <available|fetch|install|list|use|remove>")
	}
	switch args[0] {
	case "install":
		if len(args) < 2 {
			return fmt.Errorf("usage: reims-go runtime install <archive.tar.zst|zip>")
		}
		inst, err := rt.InstallFromArchive(cfg, args[1])
		if err != nil {
			return err
		}
		cfg.ActiveRuntime = inst.Commit
		if err := config.Save("", cfg); err != nil {
			return err
		}
		fmt.Println(i18n.T(loc, "runtime.installed", inst.Commit, inst.Dir))
		return nil
	case "list":
		list, err := rt.List(cfg)
		if err != nil {
			return err
		}
		if len(list) == 0 {
			fmt.Println(i18n.T(loc, "runtime.empty"))
			return nil
		}
		for _, item := range list {
			mark := " "
			if item.Active {
				mark = "*"
			}
			kind := item.Kind
			if kind == "" {
				kind = item.Manifest.EffectiveKind()
			}
			apiVer := item.Manifest.EffectiveRuntimeAPI()
			caps := strings.Join(item.Manifest.EffectiveCapabilities(), ",")
			if caps != "" {
				caps = " [" + caps + "]"
			}
			fmt.Printf("%s %-11s %-12s api=%-6s %s%s (%s)\n", mark, kind, item.Commit, apiVer, item.Manifest.QemuVersion, caps, item.Dir)
		}
		return nil
	case "use":
		if len(args) < 2 {
			return fmt.Errorf("usage: reims-go runtime use <commit>")
		}
		list, err := rt.List(cfg)
		if err != nil {
			return err
		}
		for _, item := range list {
			if item.Commit == args[1] {
				cfg.ActiveRuntime = item.Commit
				if err := config.Save("", cfg); err != nil {
					return err
				}
				fmt.Println(i18n.T(loc, "runtime.activated", item.Commit))
				return nil
			}
		}
		return fmt.Errorf("%s", i18n.T(loc, "runtime.not_found", args[1]))
	case "remove", "rm", "delete":
		if len(args) < 2 {
			return fmt.Errorf("usage: reims-go runtime remove <commit>")
		}
		inst, err := rt.Remove(cfg, args[1])
		if err != nil {
			switch {
			case errors.Is(err, rt.ErrNotFound):
				return fmt.Errorf("%s", i18n.T(loc, "runtime.not_found", args[1]))
			case errors.Is(err, rt.ErrRemoveActive):
				return fmt.Errorf("%s", i18n.T(loc, "runtime.remove_active", args[1]))
			case errors.Is(err, rt.ErrRuntimeInUse):
				return fmt.Errorf("%s", i18n.T(loc, "runtime.remove_in_use", args[1]))
			default:
				return err
			}
		}
		fmt.Println(i18n.T(loc, "runtime.removed", inst.Commit, inst.Dir))
		return nil
	case "available":
		return cmdRuntimeAvailable(cfg, loc, args[1:])
	case "fetch":
		return cmdRuntimeFetch(cfg, loc, args[1:])
	default:
		return fmt.Errorf("unknown runtime subcommand %q", args[0])
	}
}

func cmdVM(cfg *config.Config, loc i18n.Locale, args []string, viaWindow bool) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: reims-go vm <list|create|set|start|stop|suspend|resume|discard-suspend|eject|type|goldengate-status|inspect-goldengate-ipsw|import-goldengate|build-goldengate>")
	}
	switch args[0] {
	case "goldengate-status", "inspect-goldengate-ipsw", "import-goldengate", "build-goldengate":
		return cmdGoldenGate(cfg, args, viaWindow)
	}
	prep, err := vmstart.New(*cfg, func(line string) { fmt.Fprintln(os.Stderr, line) })
	if err != nil {
		return err
	}
	client, active := prep.Client, &prep.Runtime
	ctx := context.Background()

	switch args[0] {
	case "list":
		vms, err := client.ListRaw(ctx)
		if err != nil {
			return err
		}
		if len(vms) == 0 {
			fmt.Println(i18n.T(loc, "vm.empty"))
			return nil
		}
		for i := range vms {
			if st, _ := vms[i]["state"].(string); st == "stopped" {
				if dir, _ := vms[i]["dir"].(string); reims.HasSuspendState(dir) {
					vms[i]["state"] = "suspended"
				}
			}
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(vms)
	case "create":
		opts, driverID, err := parseVMCreate(loc, args[1:])
		if err != nil {
			return err
		}
		name := opts.Name
		// Route non-reims guest drivers through the plugin Driver Router (§5.3, §10).
		if strings.TrimSpace(driverID) != "" && driverID != driver.BuiltinReimsMacOSDriverID {
			mgr, router, err := openCLIPluginManager(cfg, false)
			if err != nil {
				return err
			}
			defer mgr.Close()
			drv, err := router.DriverByID(driverID)
			if err != nil {
				return err
			}
			req := driver.CreateRequest{
				DriverID: drv.ID(),
				Name:     name,
				Dir:      opts.Dir,
				Options: map[string]any{
					"cpus":      opts.CPUs,
					"memory":    opts.Memory,
					"disk_size": opts.DiskSize,
				},
			}
			if issues := drv.ValidateCreate(ctx, req); len(issues) > 0 {
				return fmt.Errorf("%s", issues[0].Message)
			}
			if err := drv.Create(ctx, req, os.Stdout, os.Stderr); err != nil {
				return err
			}
			if opts.Start {
				return drv.Start(ctx, name, os.Stdout, os.Stderr)
			}
			return nil
		}
		startAfterCreate := opts.Start
		opts.Start = false
		existingVMs, _ := client.List(ctx)
		if removed, rerr := reims.CleanAbortedCreateDir(cfg.XDGDataDir(), opts, existingVMs); rerr == nil && removed != "" {
			fmt.Fprintf(os.Stderr, "Removed unfinished directory from earlier interrupted create: %s\n", removed)
		}
		if opts.OpenCore == "" && installer.ShouldPrefetchOcBinaryData(active.Manifest.UtilCommit, active.Manifest.UtilVersion) {
			if err := installer.EnsureCachedAsset(ctx, cfg.XDGCacheDir(), installer.OcBinaryDataAsset, nil, nil); err != nil {
				fmt.Fprintf(os.Stderr, "OpenCore resource pre-fetch skipped (reims-ctl will retry): %v\n", err)
			}
		}
		if err := client.CreateWithCustomOpenCore(ctx, opts, os.Stdout, os.Stderr); err != nil {
			return err
		}
		if postSet, ok := reims.PostCreateSetOpts(opts); ok {
			if serr := client.Set(ctx, postSet, os.Stdout, os.Stderr); serr != nil {
				fmt.Fprintf(os.Stderr, "Warning: could not apply post-create defaults: %v\n", serr)
			}
		}
		if opts.GuestLang != "" {
			vmDir := opts.Dir
			if d, serr := client.Show(ctx, name); serr == nil && d.Directory != "" {
				vmDir = d.Directory
			} else if vmDir == "" {
				vmDir = filepath.Join(cfg.XDGDataDir(), "reims-ctl", "vms", name)
			}
			if lerr := prep.ApplyGuestLang(ctx, vmDir, opts.GuestLang, false); lerr != nil {
				fmt.Fprintf(os.Stderr, "Warning: could not apply macOS language (%s): %v\n", opts.GuestLang, lerr)
			}
		}
		if startAfterCreate {
			if err := startVM(ctx, cfg, prep, name, viaWindow); err != nil {
				return err
			}
		}
		fmt.Println("\n" + i18n.T(loc, "vm.install_guide.title"))
		fmt.Println(i18n.T(loc, "vm.install_guide.step1"))
		fmt.Println(i18n.T(loc, "vm.install_guide.step2"))
		fmt.Println(i18n.T(loc, "vm.install_guide.step3", name))
		return nil
	case "set":
		fs := flag.NewFlagSet("vm set", flag.ContinueOnError)
		cpus := fs.Int("cpus", 0, "vCPU count")
		mem := fs.String("memory", "", "RAM size")
		gpu := fs.String("gpu", "", "GPU selector or Vulkan ICD JSON")
		res := fs.String("resolution", "", "Window resolution WIDTHxHEIGHT")
		audioBackend := fs.String("audio-backend", "", "Audio backend (auto, dsound, none, wav)")
		guestLang := fs.String("guest-lang", "", "macOS boot/recovery language prev-lang:kbd (e.g. zh-Hans:0, en-US:0)")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return fmt.Errorf("usage: reims-go vm set [flags] <name>")
		}
		setOpts := reims.SetOpts{
			Name:         fs.Arg(0),
			CPUs:         *cpus,
			Memory:       *mem,
			GPU:          *gpu,
			Resolution:   *res,
			AudioBackend: strings.TrimSpace(*audioBackend),
			GuestLang:    strings.TrimSpace(*guestLang),
		}
		d, release, err := vmstart.LockVM(ctx, client, setOpts.Name)
		if err != nil {
			return err
		}
		defer release()
		if d.State == "stopped" && reims.HasSuspendState(d.Directory) {
			return i18n.NewCodedError(loc, "E_SET_VM_SUSPENDED", "err.suspend.action_blocked", i18n.Vars{"name": setOpts.Name}, nil)
		}
		if reims.HasCtlSetChanges(setOpts) {
			if err := client.Set(ctx, setOpts, os.Stdout, os.Stderr); err != nil {
				return err
			}
		}
		if setOpts.GuestLang != "" {
			d, err := client.Show(ctx, setOpts.Name)
			if err != nil {
				return err
			}
			if err := prep.ApplyGuestLang(ctx, d.Directory, setOpts.GuestLang, d.State == "running"); err != nil {
				return err
			}
		}
		return nil
	case "start":
		if len(args) < 2 {
			return fmt.Errorf("usage: reims-go vm start <name>")
		}
		return startVM(ctx, cfg, prep, args[1], viaWindow)
	case "stop":
		if len(args) < 2 {
			return fmt.Errorf("usage: reims-go vm stop <name>")
		}
		release, err := vmstart.LockVMForStop(ctx, client, args[1], false)
		if err != nil {
			return err
		}
		defer release()
		return client.Stop(ctx, args[1], os.Stdout, os.Stderr)
	case "suspend":
		if len(args) < 2 {
			return fmt.Errorf("usage: reims-go vm suspend <name>")
		}
		return suspendVM(ctx, cfg, prep, args[1])
	case "resume":
		if len(args) < 2 {
			return fmt.Errorf("usage: reims-go vm resume <name>")
		}
		return resumeVM(ctx, cfg, prep, args[1])
	case "discard-suspend":
		if len(args) < 2 {
			return fmt.Errorf("usage: reims-go vm discard-suspend <name>")
		}
		return discardSuspendVM(ctx, cfg, prep, args[1])
	case "eject":
		if len(args) < 2 {
			return fmt.Errorf("usage: reims-go vm eject <name>")
		}
		d, release, err := vmstart.LockVM(ctx, client, args[1])
		if err != nil {
			return err
		}
		defer release()
		if d.State == "stopped" && reims.HasSuspendState(d.Directory) {
			return i18n.NewCodedError(loc, "E_VM_EJECT_SUSPENDED", "err.suspend.action_blocked", i18n.Vars{"name": args[1]}, nil)
		}
		return client.Eject(ctx, args[1], os.Stdout, os.Stderr)
	case "type":
		// Paste as keystrokes: the text argument, else stdin.
		if len(args) < 2 {
			return fmt.Errorf("usage: reims-go vm type <name> [text]  (no text: read stdin)")
		}
		text := strings.Join(args[2:], " ")
		if len(args) < 3 {
			b, err := io.ReadAll(os.Stdin)
			if err != nil {
				return err
			}
			text = strings.TrimRight(string(b), "\r\n")
		}
		d, err := client.Show(ctx, args[1])
		if err != nil {
			return err
		}
		n, err := qmp.TypeIntoVM(ctx, d.Directory, text, nil)
		if err != nil {
			return err
		}
		fmt.Println(i18n.T(loc, "vm.typed", n))
		return nil
	case "resize":
		if len(args) < 3 {
			return fmt.Errorf("usage: reims-go vm resize <name> <size>  (e.g. 256G or +64G)")
		}
		d, release, err := vmstart.LockVM(ctx, client, args[1])
		if err != nil {
			return err
		}
		defer release()
		if d.State == "running" {
			return fmt.Errorf("%s", i18n.T(loc, "vm.resize.stop_first", args[1]))
		}
		if reims.HasSuspendState(d.Directory) {
			return i18n.NewCodedError(loc, "E_RESIZE_VM_SUSPENDED", "err.suspend.action_blocked", i18n.Vars{"name": args[1]}, nil)
		}
		diskPath := resolveCLIDiskPath(d)
		res, err := reims.ResizeDisk(ctx, active.QemuImgPath(), client.Env, diskPath, args[2], os.Stdout, os.Stderr)
		if err != nil {
			return err
		}
		fmt.Println(i18n.T(loc, "vm.resize.done",
			args[1], float64(res.OldVirtualBytes)/float64(1<<30), float64(res.NewVirtualBytes)/float64(1<<30), res.GuestExpandCmd))
		return nil
	case "compact":
		if len(args) < 2 {
			return fmt.Errorf("usage: reims-go vm compact <name>")
		}
		d, release, err := vmstart.LockVM(ctx, client, args[1])
		if err != nil {
			return err
		}
		defer release()
		if d.State == "running" {
			return fmt.Errorf("%s", i18n.T(loc, "vm.compact.stop_first", args[1]))
		}
		if reims.HasSuspendState(d.Directory) {
			return i18n.NewCodedError(loc, "E_COMPACT_VM_SUSPENDED", "err.suspend.action_blocked", i18n.Vars{"name": args[1]}, nil)
		}
		diskPath := resolveCLIDiskPath(d)
		res, err := reims.CompactDisk(ctx, active.QemuImgPath(), client.Env, diskPath, os.Stdout, os.Stderr)
		if err != nil {
			return err
		}
		fmt.Println(i18n.T(loc, "vm.compact.done",
			args[1], float64(res.BeforeBytes)/float64(1<<30), float64(res.AfterBytes)/float64(1<<30), float64(res.ReclaimedBytes)/float64(1<<30)))
		return nil
	default:
		return fmt.Errorf("unknown vm subcommand %q", strings.Join(args, " "))
	}
}

func parseVMCreate(loc i18n.Locale, args []string) (reims.CreateOpts, string, error) {
	fs := flag.NewFlagSet("vm create", flag.ContinueOnError)
	driverID := fs.String("driver", driver.BuiltinReimsMacOSDriverID, "Guest VM driver ID (default: builtin.driver.reims-macos)")
	var opts reims.CreateOpts
	fs.StringVar(&opts.Dir, "dir", "", "Custom VM directory")
	fs.StringVar(&opts.MacOS, "macos", "", "macOS version (default tahoe for a new disk)")
	fs.StringVar(&opts.Disk, "disk", "", "Existing system disk image")
	fs.StringVar(&opts.DiskMode, "disk-mode", "", "Existing disk mode")
	fs.StringVar(&opts.OpenCore, "opencore", "", "Custom OpenCore image with OVMF beside it")
	fs.IntVar(&opts.CPUs, "cpus", 8, "vCPU count")
	fs.StringVar(&opts.Memory, "memory", "16G", "RAM size (e.g. 8G, 16G)")
	fs.StringVar(&opts.DiskSize, "disk-size", "128G", "New disk size (e.g. 128G)")
	fs.StringVar(&opts.GPU, "gpu", "auto", "GPU selector or Vulkan ICD JSON path")
	opts.Capture = fs.Bool("capture", false, "Capture keyboard and mouse on window click")
	opts.Logs = fs.Bool("logs", true, "Keep graphics and serial logs")
	fs.StringVar(&opts.GuestLang, "guest-lang", opencore.DefaultGuestLang(loc), "macOS boot/recovery language prev-lang:kbd (e.g. zh-Hans:0, en-US:0)")
	fs.BoolVar(&opts.Start, "start", false, "Start VM immediately after creation")
	if err := fs.Parse(args); err != nil {
		return opts, "", err
	}
	if fs.NArg() < 1 {
		return opts, "", fmt.Errorf("usage: reims-go vm create [flags] <name>")
	}
	opts.Name = fs.Arg(0)
	opts.GuestLang = strings.TrimSpace(opts.GuestLang)
	if opts.Disk != "" {
		opts.SourceMode = "disk"
	} else if opts.MacOS == "" {
		opts.MacOS = "tahoe"
	}
	if *driverID == driver.BuiltinReimsMacOSDriverID || strings.TrimSpace(*driverID) == "" {
		if issues := reims.ValidateCreateLocalized(opts, host.Report{}, loc); len(issues) != 0 {
			return opts, "", errors.New(issues[0].Message)
		}
	}
	return opts, *driverID, nil
}

func resolveCLIDiskPath(d reims.VMDetail) string {
	raw := strings.TrimSpace(d.Disk)
	if idx := strings.Index(raw, " ("); idx > 0 {
		raw = strings.TrimSpace(raw[:idx])
	}
	if raw != "" {
		if filepath.IsAbs(raw) {
			return raw
		}
		if d.Directory != "" {
			return filepath.Join(d.Directory, raw)
		}
	}
	if d.Directory != "" {
		return filepath.Join(d.Directory, "disk.qcow2")
	}
	return ""
}
