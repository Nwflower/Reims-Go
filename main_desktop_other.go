//go:build !windows && !bindings

package main

import (
	"context"
	"fmt"
	"os"

	"github.com/Nwflower/reims-go/internal/app"
	"github.com/Nwflower/reims-go/internal/appwindow"
	"github.com/Nwflower/reims-go/internal/cli"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/uihost"
	"github.com/Nwflower/reims-go/internal/uihost/wailsadapter"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/mac"
)

func desktopRole([]string) (bool, error) { return false, nil }

func runDesktop(launch appwindow.WindowArgs, firstRun bool, releaseStartup func()) error {
	facilities := host.Platform()
	desktopApp, hooks := app.New(trayIconPNG, launch, wailsadapter.New())
	// A simulated first launch must open its own window even when an installed
	// instance is already running. The test mode requires a separate location file.
	instanceLock := &options.SingleInstanceLock{
		UniqueId: cli.InstanceID,
		OnSecondInstanceLaunch: func(data options.SecondInstanceData) {
			hooks.OnSecondInstanceLaunch(uihost.SecondInstanceEvent{Args: data.Args, WorkingDirectory: data.WorkingDirectory})
		},
	}
	if firstRun {
		instanceLock = nil
	}
	err := wails.Run(&options.App{
		Title:              "Reims-Go",
		StartHidden:        launch.Background,
		SingleInstanceLock: instanceLock,
		Width:              1280,
		Height:             820,
		MinWidth:           960,
		MinHeight:          640,
		// Hosts with NativeTitleBar (macOS and Linux) keep the platform window frame.
		Frameless: !facilities.NativeTitleBar,
		Mac: &mac.Options{
			TitleBar: mac.TitleBarHidden(),
		},
		DragAndDrop: &options.DragAndDrop{
			EnableFileDrop:     true,
			DisableWebViewDrop: true,
			CSSDropProperty:    "--wails-drop-target",
			CSSDropValue:       "drop",
		},
		AssetServer: &assetserver.Options{
			Assets:  newCompressedAssetsFS(assets),
			Handler: desktopApp.PluginAssetHandler(),
		},
		BackgroundColour: &options.RGBA{R: 28, G: 28, B: 30, A: 255},
		Windows:          wailsWindowsOptions(hooks),
		OnStartup: func(ctx context.Context) {
			if err := host.GuardDialogFocus(); err != nil {
				fmt.Fprintln(os.Stderr, err)
			}
			releaseStartup()
			hooks.OnStartup(ctx)
		},
		OnBeforeClose: hooks.OnBeforeClose,
		OnShutdown:    hooks.OnShutdown,
		Bind: []any{
			desktopApp,
		},
	})
	if err != nil {
		println("Error:", err.Error())
	}
	return nil
}
