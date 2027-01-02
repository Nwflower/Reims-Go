//go:build windows

package plugin_test

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
	"unsafe"

	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/pkg/pluginsdk"
	"golang.org/x/sys/windows"
)

type sandboxProbe struct {
	Container      bool
	FileDenied     bool
	LoopbackDenied bool
	NoSecrets      bool
	Sandbox        string
}

func TestSandboxChild(t *testing.T) {
	if filepath.Base(os.Args[0]) != "sidecar.exe" {
		return
	}
	srv := pluginsdk.New()
	srv.Handle("probe", func(_ context.Context, raw json.RawMessage) (any, error) {
		var req struct{ Path, Addr string }
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		var tokenFlag, n uint32
		const tokenIsAppContainer = 29
		if err := windows.GetTokenInformation(windows.GetCurrentProcessToken(), tokenIsAppContainer, (*byte)(unsafe.Pointer(&tokenFlag)), 4, &n); err != nil {
			return nil, err
		}
		_, fileErr := os.ReadFile(req.Path)
		conn, netErr := net.DialTimeout("tcp", req.Addr, time.Second)
		if conn != nil {
			conn.Close()
		}
		info := srv.InitInfo()
		return sandboxProbe{tokenFlag == 1, os.IsPermission(fileErr), netErr != nil, os.Getenv("REIMS_SECRET") == "" && info.AppDataRoot == "" && info.DataDir == "", info.Sandbox}, nil
	})
	if err := srv.Serve(context.Background()); err != nil {
		os.Exit(2)
	}
	os.Exit(0)
}

func TestAppContainerStdio(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	secret := filepath.Join(dir, "private.txt")
	if err := os.WriteFile(secret, []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	t.Setenv("REIMS_SECRET", "not sent")
	data := filepath.Join(dir, "data")
	sup := plugin.NewSidecarSupervisor(plugin.SidecarOptions{
		PluginID: "test.sandbox", Sandbox: plugin.SandboxAppContainer, ExePath: exe,
		Args: []string{"-test.run=^TestSandboxChild$"}, DataDir: data, AppDataRoot: dir,
	})
	defer sup.Stop()
	// Profile creation and executable staging may be slow on a busy Windows host.
	// The supervisor still enforces its own handshake deadline.
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var got sandboxProbe
	if err := sup.Call(ctx, "probe", map[string]string{"Path": secret, "Addr": ln.Addr().String()}, &got); err != nil {
		t.Fatal(err)
	}
	if !got.Container || !got.FileDenied || !got.LoopbackDenied || !got.NoSecrets || got.Sandbox != plugin.SandboxAppContainer {
		t.Fatalf("sandbox probe: %+v", got)
	}
	sup.Stop()
	if entries, err := os.ReadDir(data); err != nil || len(entries) != 0 {
		t.Fatalf("staged executable not cleaned: %v %v", entries, err)
	}
}
