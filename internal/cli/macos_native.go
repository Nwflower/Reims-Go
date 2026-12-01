package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/macos/guest"
	"github.com/Nwflower/reims-go/internal/macos/installer"
	"github.com/Nwflower/reims-go/internal/macos/opencore"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/macos/startprep"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/qmp"
)

func defaultMacOSGuestLang(loc i18n.Locale) string { return opencore.DefaultGuestLang(loc) }

func requireCLIMacOSEnabled(cfg *config.Config, loc i18n.Locale) error {
	st, err := plugin.NewStateStore(plugin.NewPluginsLayout(cfg.DataRoot).Root).Load()
	if err != nil {
		return err
	}
	if entry := st.Plugins[guest.ID]; entry != nil && !entry.Enabled {
		return errors.New(i18n.T(loc, "err.macos.disabled"))
	}
	return nil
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
	fs.StringVar(&opts.GuestLang, "guest-lang", defaultMacOSGuestLang(loc), "macOS boot/recovery language prev-lang:kbd (e.g. zh-Hans:0, en-US:0)")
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

func createMacOSVM(ctx context.Context, cfg *config.Config, loc i18n.Locale, opts reims.CreateOpts, viaWindow bool) error {
	if err := requireCLIMacOSEnabled(cfg, loc); err != nil {
		return err
	}
	prep, err := startprep.New(*cfg, func(line string) { fmt.Fprintln(os.Stderr, line) })
	if err != nil {
		return err
	}
	client := prep.Client
	startAfterCreate := opts.Start
	opts.Start = false
	existingVMs, _ := client.List(ctx)
	if removed, rerr := reims.CleanAbortedCreateDir(cfg.XDGDataDir(), opts, existingVMs); rerr == nil && removed != "" {
		fmt.Fprintf(os.Stderr, "Removed unfinished directory from earlier interrupted create: %s\n", removed)
	}
	if opts.OpenCore == "" && installer.ShouldPrefetchOcBinaryData(prep.Runtime.Manifest.UtilCommit, prep.Runtime.Manifest.UtilVersion) {
		if err := installer.EnsureCachedAsset(ctx, cfg.XDGCacheDir(), installer.OcBinaryDataAsset, nil, nil); err != nil {
			fmt.Fprintf(os.Stderr, "OpenCore resource pre-fetch skipped (reims-ctl will retry): %v\n", err)
		}
	}
	if err := client.CreateWithCustomOpenCore(ctx, opts, os.Stdout, os.Stderr); err != nil {
		return err
	}
	createdDir := strings.TrimSpace(opts.Dir)
	if det, err := client.Show(ctx, opts.Name); err == nil && det.Directory != "" {
		createdDir = det.Directory
	}
	if createdDir == "" {
		createdDir = filepath.Join(cfg.XDGDataDir(), "reims-ctl", "vms", opts.Name)
	}
	if err := driver.WriteOwnerDriver(createdDir, driver.BuiltinReimsMacOSDriverID); err != nil {
		return err
	}
	if postSet, ok := reims.PostCreateSetOpts(opts); ok {
		if err := client.Set(ctx, postSet, os.Stdout, os.Stderr); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: could not apply post-create defaults: %v\n", err)
		}
	}
	if opts.GuestLang != "" {
		vmDir := opts.Dir
		if det, err := client.Show(ctx, opts.Name); err == nil && det.Directory != "" {
			vmDir = det.Directory
		} else if vmDir == "" {
			vmDir = filepath.Join(cfg.XDGDataDir(), "reims-ctl", "vms", opts.Name)
		}
		if err := prep.ApplyGuestLang(ctx, vmDir, opts.GuestLang, false); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: could not apply macOS language (%s): %v\n", opts.GuestLang, err)
		}
	}
	if startAfterCreate {
		if err := startVMWithDriver(ctx, cfg, driver.BuiltinReimsMacOSDriverID, opts.Name, viaWindow); err != nil {
			return err
		}
	}
	fmt.Println("\n" + i18n.T(loc, "vm.install_guide.title"))
	fmt.Println(i18n.T(loc, "vm.install_guide.step1"))
	fmt.Println(i18n.T(loc, "vm.install_guide.step2"))
	fmt.Println(i18n.T(loc, "vm.install_guide.step3", opts.Name))
	return nil
}

func typeMacOSVM(ctx context.Context, cfg *config.Config, loc i18n.Locale, args []string) error {
	if len(args) < 2 {
		return fmt.Errorf("usage: reims-go vm type <name> [text]  (no text: read stdin)")
	}
	if err := requireCLIMacOSEnabled(cfg, loc); err != nil {
		return err
	}
	prep, err := startprep.New(*cfg, func(line string) { fmt.Fprintln(os.Stderr, line) })
	if err != nil {
		return err
	}
	text := strings.Join(args[2:], " ")
	if len(args) < 3 {
		raw, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		text = strings.TrimRight(string(raw), "\r\n")
	}
	detail, err := prep.Client.Show(ctx, args[1])
	if err != nil {
		return err
	}
	n, err := qmp.TypeIntoVM(ctx, detail.Directory, text, nil)
	if err != nil {
		return err
	}
	fmt.Println(i18n.T(loc, "vm.typed", n))
	return nil
}
