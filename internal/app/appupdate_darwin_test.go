package app

import (
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
)

func TestManualUpdateRejectsAutomaticActions(t *testing.T) {
	a := &App{cfg: config.Default()}
	if _, err := a.DownloadAppUpdate(); err == nil {
		t.Fatal("download accepted")
	}
	if err := a.InstallAppUpdate(); err == nil || a.shell.quitMode != "" {
		t.Fatal("replacement accepted")
	}
}
