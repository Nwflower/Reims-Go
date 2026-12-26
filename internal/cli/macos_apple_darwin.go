//go:build darwin

package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/lifecycle"
	vmsvc "github.com/Nwflower/reims-go/internal/service/vm"
)

func printAppleUsage(loc i18n.Locale) {
	fmt.Println(i18n.T(loc, "cli.usage.apple.header"))
	fmt.Println(i18n.T(loc, "cli.usage.line_cmd"))
	fmt.Println()
	for _, k := range []string{
		"cli.usage.apple.doctor", "cli.usage.apple.create", "cli.usage.cmd_vm_list",
		"cli.usage.apple.start", "cli.usage.apple.stop", "cli.usage.apple.delete",
		"cli.usage.cmd_vm_set", "cli.usage.cmd_plugin", "cli.usage.cmd_version",
	} {
		fmt.Println(i18n.T(loc, k))
	}
}

func printAppleVirtualizationStatus(loc i18n.Locale, status *host.AppleVirtualizationStatus) {
	key := "doctor.apple_virtualization.ready"
	if !status.Ready {
		key = "doctor.apple_virtualization.unavailable"
	}
	fmt.Printf("%-36s: %s\n", "Apple Virtualization", i18n.T(loc, key))
	if status.Detail != "" {
		fmt.Fprintln(os.Stderr, status.Detail)
	}
}

func createAppleVM(ctx context.Context, cfg *config.Config, id, name, dir, ipsw string, cpus int, mem, disk string, start bool, flags *flag.FlagSet) error {
	options := map[string]any{"restore_path": ipsw}
	var unsupported error
	flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "driver", "ipsw", "start":
		case "cpus":
			options["cpus"] = cpus
		case "memory":
			options["memory"] = mem
		case "disk-size":
			options["disk_size"] = disk
		default:
			unsupported = fmt.Errorf("--%s is not supported by the Apple Virtualization driver", f.Name)
		}
	})
	if unsupported != nil {
		return unsupported
	}
	if dir != "" {
		return errors.New("the Apple Virtualization driver manages its VM directories under the data folder")
	}
	mgr, router, err := openCLIPluginManager(cfg, false)
	if err != nil {
		return err
	}
	defer mgr.Close()
	ctx, cancel := signal.NotifyContext(ctx, os.Interrupt)
	defer cancel()
	req := driver.CreateRequest{DriverID: id, Name: name, Options: options}
	var lc *lifecycle.Service
	if start {
		lc = lifecycle.New(mgr.Registry(), router, nil)
	}
	_, err = vmsvc.CreateWithDriver(ctx, mgr.Registry(), router, lc, req, vmsvc.CreateOptions{
		Stdout: os.Stdout,
		Stderr: os.Stderr,
		Start:  start,
	})
	return err
}
