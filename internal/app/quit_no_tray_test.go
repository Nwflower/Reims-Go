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
