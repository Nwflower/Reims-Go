//go:build unix

package control

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/testutil/socketdir"
)

func shortPrivateDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "rg")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestUnixControlSocketPathUsesRuntimeDir(t *testing.T) {
	cfgHome := shortPrivateDir(t)
	runtimeDir := shortPrivateDir(t)
	t.Setenv("XDG_CONFIG_HOME", cfgHome)
	t.Setenv("XDG_RUNTIME_DIR", runtimeDir)
	t.Setenv("HOME", cfgHome)
	path := PipeName()
	wantDir := filepath.Join(runtimeDir, "reims-go")
	if filepath.Dir(path) != wantDir {
		t.Fatalf("socket dir = %q, want %q (len=%d)", filepath.Dir(path), wantDir, len(path))
	}
	if !strings.HasPrefix(filepath.Base(path), "control-") || !strings.HasSuffix(path, ".sock") {
		t.Fatalf("unexpected socket name %q", path)
	}
	if strings.Contains(path, `\\.\pipe\`) {
		t.Fatalf("unix endpoint still used a Windows pipe name: %q", path)
	}
}

func TestUnixControlListenDialRoundTrip(t *testing.T) {
	socket := filepath.Join(socketdir.New(t), "control.sock")
	server, err := ListenWithOptions(socket, func(ctx context.Context, pluginID, channel string, message json.RawMessage) (json.RawMessage, error) {
		if pluginID != "p" || channel != "mcp" {
			t.Errorf("unexpected target %s/%s", pluginID, channel)
		}
		return json.RawMessage(`{"ok":true}`), nil
	}, Options{InitialGeneration: 1, CheckRoot: func(string, uint64) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()

	info, err := os.Stat(socket)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("socket perm = %o, want 0600", info.Mode().Perm())
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	enc := json.NewEncoder(conn)
	if err := enc.Encode(Request{Hello: &ConnectHello{Version: ConnectVersion, DataRoot: t.TempDir()}, PluginID: "p", Channel: "mcp"}); err != nil {
		t.Fatal(err)
	}
	var hello Response
	if err := json.NewDecoder(conn).Decode(&hello); err != nil || hello.Ack == nil {
		t.Fatal("missing session handshake", err)
	}
	if err := enc.Encode(Request{PluginID: "p", Channel: "mcp", Message: json.RawMessage(`{"id":1}`), RequestID: json.RawMessage(`1`)}); err != nil {
		t.Fatal(err)
	}
	if err := enc.Encode(Request{CloseInput: true}); err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(conn)
	if !sc.Scan() {
		t.Fatal("no control response")
	}
	var resp Response
	if err := json.Unmarshal(sc.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Error != "" || string(resp.Message) != `{"ok":true}` {
		t.Fatalf("response = %+v", resp)
	}
}

func TestUnixControlReclaimsAStaleSocket(t *testing.T) {
	socket := filepath.Join(socketdir.New(t), "stale.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(socket); err != nil {
		t.Fatal("expected a leftover socket after an unclean close")
	}
	server, err := ListenWithOptions(socket, func(context.Context, string, string, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`null`), nil
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
}

func TestUnixControlCallUsesPipeName(t *testing.T) {
	cfgHome := shortPrivateDir(t)
	runtimeDir := shortPrivateDir(t)
	t.Setenv("XDG_CONFIG_HOME", cfgHome)
	t.Setenv("XDG_RUNTIME_DIR", runtimeDir)
	t.Setenv("HOME", cfgHome)
	server, err := ListenWithOptions(PipeName(), func(ctx context.Context, pluginID, channel string, message json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"n":1}`), nil
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var out map[string]int
	if err := Call(ctx, HostPluginID, ChannelAutoInstall, map[string]string{"q": "1"}, &out); err != nil {
		t.Fatal(err)
	}
	if out["n"] != 1 {
		t.Fatalf("payload = %#v", out)
	}
}

func TestUnixControlDialFallsBackAcrossSessionDirs(t *testing.T) {
	cfgHome := shortPrivateDir(t)
	runtimeDir := shortPrivateDir(t)
	t.Setenv("XDG_CONFIG_HOME", cfgHome)
	t.Setenv("HOME", cfgHome)
	// Simulate desktop started without XDG_RUNTIME_DIR (listening under XDG_CONFIG_HOME),
	// then CLI invoked with a different XDG_RUNTIME_DIR.
	t.Setenv("XDG_RUNTIME_DIR", "")
	desktopSock := PipeName()
	server, err := ListenWithOptions(desktopSock, func(ctx context.Context, pluginID, channel string, message json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"ok":true}`), nil
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()

	t.Setenv("XDG_RUNTIME_DIR", runtimeDir)
	if PipeName() == desktopSock {
		t.Fatalf("expected CLI primary path to differ when XDG_RUNTIME_DIR changes")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var out map[string]bool
	if err := Call(ctx, HostPluginID, ChannelAutoInstall, map[string]string{"q": "1"}, &out); err != nil {
		t.Fatalf("Call fallback across session dirs failed: %v", err)
	}
	if !out["ok"] {
		t.Fatalf("payload = %#v", out)
	}
}
