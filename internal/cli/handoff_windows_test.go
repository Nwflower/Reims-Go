package cli

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/control"
)

func TestLegacyWindowRejectsVMOperations(t *testing.T) {
	root := t.TempDir()
	t.Setenv("LOCALAPPDATA", root)
	t.Setenv("REIMS_GO_DATA_ROOT", root)
	t.Setenv("REIMS_GO_FIRST_RUN", "0")
	original := findWindow
	defer func() { findWindow = original }()
	// Use a sentinel rather than sending messages to any installed desktop.
	findWindow = func() uintptr { return 1 }
	cfg := &config.Config{DataRoot: root}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	for _, resume := range []bool{false, true} {
		if err := runInWindow(ctx, cfg, "linux", "same", resume, true); err == nil || !strings.Contains(err.Error(), "only supports focus") {
			t.Fatalf("resume=%v: %v", resume, err)
		}
	}
	if ForwardVMClose("same", root) {
		t.Fatal("legacy close accepted")
	}
	for _, args := range [][]string{{"--close-vm=same"}, {"--start-vm=same"}, {"--resume-vm=same"}, {"--background"}} {
		if sent, err := ForwardSecondInstance(ctx, args); sent || err == nil || !strings.Contains(err.Error(), "only supports focus") {
			t.Fatalf("%v: %v %v", args, sent, err)
		}
	}
}

func TestFirstRunPluginAndAutoInstallControlIsolation(t *testing.T) {
	t.Setenv("REIMS_GO_FIRST_RUN", "0")
	installed := control.PipeName()
	var touched atomic.Int32
	start := func(name string, sessions *atomic.Int32) *control.Server {
		t.Helper()
		server, err := control.ListenWithOptions(name, func(context.Context, string, string, json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage("true"), nil
		}, control.Options{
			InitialGeneration: 1,
			CheckRoot:         func(string, uint64) error { return nil },
			OnSessionStart:    func(string) { sessions.Add(1) },
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { server.Close() })
		return server
	}
	start(installed, &touched)
	t.Setenv("REIMS_GO_FIRST_RUN", "1")
	root := t.TempDir()
	t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(root, "location.json"))
	if control.PipeName() == installed {
		t.Fatal("shared control endpoint")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if conn, err := dialPluginControl(ctx, root); err == nil {
		conn.Close()
		t.Fatal("plugin reached installed desktop")
	}
	req := control.AutoInstallRequest{Action: "status", DataRoot: root}
	if err := callDesktopAutoInstall(ctx, req, nil); err == nil {
		t.Fatal("autoinstall reached installed desktop")
	}
	var isolated atomic.Int32
	start(control.PipeName(), &isolated)
	conn, err := dialPluginControl(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verifyPluginHost(ctx, conn, control.ConnectHello{Version: control.ConnectVersion, DataRoot: root}, "p", "mcp"); err != nil {
		conn.Close()
		t.Fatal(err)
	}
	conn.Close()
	var ok bool
	if err := callDesktopAutoInstall(ctx, req, &ok); err != nil || !ok || touched.Load() != 0 || isolated.Load() != 2 {
		t.Fatalf("installed=%d isolated=%d err=%v", touched.Load(), isolated.Load(), err)
	}
}
