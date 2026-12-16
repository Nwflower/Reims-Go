//go:build !windows

package app

import (
	"context"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
)

func TestClosingDesktopWithoutSystemTray(t *testing.T) {
	a := &App{cfg: config.Default()}
	a.startTray()
	if a.shell.trayMgr != nil {
		t.Fatal("host without a system tray must not register a tray manager")
	}
	if a.beforeClose(context.Background()) {
		t.Fatal("closing the window must not hide it to an unavailable tray")
	}
}

func TestUnsupportedPreferencesLeaveExistingChoicesIntact(t *testing.T) {
	a := &App{cfg: config.Default()}
	a.cfg.EnableHypervisorSwitch = true
	a.cfg.AutoPinPCores = true
	if a.SetEnableHypervisorSwitch(false) == nil || a.SetAutoPinPCores(false) == nil || !a.cfg.EnableHypervisorSwitch || !a.cfg.AutoPinPCores {
		t.Fatal("unsupported preferences changed")
	}
}
