//go:build windows && !bindings

package main

import (
	"errors"
	"os"

	"github.com/Nwflower/reims-go/internal/app"
	"github.com/Nwflower/reims-go/internal/appwindow"
	"github.com/Nwflower/reims-go/internal/cli"
	"github.com/Nwflower/reims-go/internal/desktopcore"
	"github.com/Nwflower/reims-go/internal/hostcli"
	"github.com/Nwflower/reims-go/internal/nativemode/reclaim"
	"github.com/Nwflower/reims-go/internal/uihost/wailsadapter"
	"github.com/Nwflower/reims-go/internal/uishell"
)

func desktopRole(args []string) (bool, error) {
	if len(args) == 0 {
		return false, nil
	}
	switch args[0] {
	case desktopcore.UIArg:
		if len(args) != 1 {
			return true, errors.New("desktop UI accepts only inherited credentials")
		}
		adapter := wailsadapter.New()
		shell := &uishell.Shell{Host: adapter, Emit: adapter.EventsEmit, Windows: wailsWindowsOptions(app.Lifecycle{})}
		return true, desktopcore.RunView(shell, newCompressedAssetsFS(assets))
	case "reims-host":
		return true, hostcli.Run(args[1:], os.Stdout)
	}
	for _, role := range []reclaim.TrustedLaunchRole{reclaim.RoleHostSupervisor, reclaim.RoleWatchdog, reclaim.RoleRMBroker} {
		argv, err := role.Arguments()
		if err == nil && len(argv) == 1 && args[0] == argv[0] {
			return true, hostcli.Run(args, os.Stdout)
		}
	}
	return false, nil
}

func runDesktop(launch appwindow.WindowArgs, firstRun bool, releaseStartup func()) error {
	return desktopcore.Run(cli.InstanceID, trayIconPNG, launch, firstRun, releaseStartup, func() string {
		return prepareWebviewUserData(firstRun, launch.TakeoverRelaunch)
	})
}
