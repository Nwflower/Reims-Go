//go:build !bindings

package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/Nwflower/reims-go/internal/app"
	"github.com/Nwflower/reims-go/internal/appwindow"
	"github.com/Nwflower/reims-go/internal/cli"
	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/selfupdate"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

//go:embed all:frontend/dist
var assets embed.FS

//go:embed build/assets/logo.png
var trayIconPNG []byte

//go:embed LICENSE
var licenseText string

//go:embed NOTICE.md
var noticeText string

// Dispatch private workers before single-instance handling so CLI-launched VMs can outlive their client.
func main() {
	args := os.Args[1:]
	if len(args) == 1 && args[0] == vmstart.BridgeWorkerArg {
		if err := vmstart.RunBridgeWorker(os.Stdin, os.Stdout); err != nil {
			_ = json.NewEncoder(os.Stdout).Encode(err.Error())
			os.Exit(1)
		}
		return
	}
	if len(args) == 3 && args[0] == host.QEMUASLRHelperArg {
		if err := host.ApplyQEMUASLR(args[1], args[2]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			if errors.Is(err, host.ErrQEMUASLRImagePolicy) {
				os.Exit(host.QEMUASLRImagePolicyExitCode)
			}
			os.Exit(1)
		}
		return
	}
	if handled, err := desktopRole(args); handled {
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if cli.IsCommand(args) {
		cli.AttachConsole()
		os.Exit(cli.Main(args))
	}
	launch, _ := appwindow.ParseWindowArgs(args)
	firstRun := os.Getenv("REIMS_GO_FIRST_RUN") == "1"
	facilities := host.Platform()
	if !facilities.Tray {
		launch.Background = false
	}
	if launch.CloseVM != "" {
		if !cli.ForwardVMClose(launch.CloseVM, launch.DataRoot) {
			os.Exit(1)
		}
		return
	}
	if launch.WaitPID != 0 {
		// Relaunched by an in-app update: let the old window exit first, or the
		// single-instance lock below hands this launch back to it.
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		_ = host.WaitProcessExit(ctx, launch.WaitPID, "")
		cancel()
	}

	if err := config.CheckFirstRunIsolation(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if err := requireWebKitHelpers(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	releaseStartup := func() {}
	if !firstRun && !launch.TakeoverRelaunch && selfupdate.Supported() == nil {
		release, err := selfupdate.LockDesktopStartup(cli.InstanceID)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
		} else {
			releaseStartup = release
			defer release()
			if !launch.Background && launch.WaitPID == 0 && launch.StartVM == "" && launch.ResumeVM == "" {
				handled, err := cli.TakeoverOrForward(cli.WindowForUpdate(), launch, selfupdate.Takeover, func(err error) {
					release()
					selfupdate.ReportTakeoverError(err)
				})
				if err != nil {
					fmt.Fprintln(os.Stderr, err)
					os.Exit(1)
				}
				if handled {
					return
				}
			}
		}
	}
	app.RegisterLicenseTexts(licenseText, noticeText)
	if err := runDesktop(launch, firstRun, releaseStartup); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
