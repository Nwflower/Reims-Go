package app

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/appwindow"
	"github.com/Nwflower/reims-go/internal/config"
)

func TestLogCaptureKeepsLastLinesOfItsSource(t *testing.T) {
	a := &App{cfg: config.Default()}
	c := a.captureLogs("m0")
	for i := 0; i < logCaptureMax+3; i++ {
		a.emitLog("m0", fmt.Sprintf("line %d", i))
	}
	a.emitLog("other", "not mine")
	lines := a.releaseLogs("m0", c)
	if len(lines) != logCaptureMax || lines[0] != "line 3" || lines[len(lines)-1] != fmt.Sprintf("line %d", logCaptureMax+2) {
		t.Fatalf("captured %q", lines)
	}
	a.emitLog("m0", "after release")
	if len(c.lines) != logCaptureMax || len(a.obs.logCaptures) != 0 {
		t.Fatal("a released capture must stop collecting")
	}
}

func TestWindowLaunchRejectsOtherLibrary(t *testing.T) {
	t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(t.TempDir(), "location.json"))
	cfg := &config.Config{DataRoot: t.TempDir()}
	other := &config.Config{DataRoot: t.TempDir()}
	a := &App{cfg: cfg}
	for _, w := range []appwindow.WindowArgs{
		{StartVM: "same", DataRoot: other.DataRoot},
		{ResumeVM: "same", StartResult: filepath.Join(other.TempDir(), "cli-start-123.json")},
		{StartVM: "same", DataRoot: cfg.DataRoot, StartResult: filepath.Join(cfg.TempDir(), "other.json")},
		{CloseVM: "same", DataRoot: other.DataRoot},
	} {
		if err := a.handleWindowArgs(w, true); err == nil || a.vm.mutations != 0 {
			t.Fatalf("accepted %#v", w)
		}
	}
}

func TestRejectedWindowLaunchReturnsResult(t *testing.T) {
	cfg := &config.Config{DataRoot: t.TempDir()}
	a := &App{cfg: cfg}
	a.shell.quitMode = "update"
	if err := os.MkdirAll(cfg.TempDir(), 0700); err != nil {
		t.Fatal(err)
	}
	for i, w := range []appwindow.WindowArgs{{StartVM: "one"}, {ResumeVM: "two"}} {
		w.DataRoot = cfg.DataRoot
		w.StartResult = filepath.Join(cfg.TempDir(), fmt.Sprintf("cli-start-%d.json", i))
		rejected := a.handleWindowArgs(w, false)
		data, err := os.ReadFile(w.StartResult)
		var result appwindow.StartResult
		if rejected == nil || err != nil || json.Unmarshal(data, &result) != nil || result.OK || result.Error != rejected.Error() {
			t.Fatalf("missing rejection: %v %v %s", rejected, err, data)
		}
	}
	outside := filepath.Join(t.TempDir(), "cli-start-123.json")
	if err := a.handleWindowArgs(appwindow.WindowArgs{StartVM: "one", StartResult: outside}, false); err == nil {
		t.Fatal("expected refusal")
	}
	if _, err := os.Stat(outside); !os.IsNotExist(err) {
		t.Fatal("wrote outside library")
	}
}

func TestStartResultPathStaysInTempDir(t *testing.T) {
	cfg := config.Default()
	cfg.DataRoot = `D:\Data\reims-go`
	a := &App{cfg: cfg}
	tmp := cfg.TempDir()

	good := filepath.Join(tmp, "cli-start-123.json")
	if got := a.startResultPath(good); got != good {
		t.Fatalf("own result file rejected: %q", got)
	}
	for _, bad := range []string{
		filepath.Join(tmp, "..", "reims-go.json"),
		filepath.Join(tmp, "sub", "cli-start-1.json"),
		filepath.Join(tmp, "notes.json"),
		`C:\Windows\cli-start-1.json`,
	} {
		if got := a.startResultPath(bad); got != "" {
			t.Errorf("startResultPath(%q) = %q, want rejected", bad, got)
		}
	}
}
