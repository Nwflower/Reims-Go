//go:build windows || unix

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/control"
	"github.com/Nwflower/reims-go/internal/dataroot"
)

func TestPluginConnectRootAndGeneration(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	t.Setenv("REIMS_GO_FIRST_RUN", "1")
	t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(a, "location.json"))
	t.Setenv("REIMS_GO_DATA_ROOT", a)
	var calls atomic.Int32
	srv, err := control.ListenWithOptions(control.PipeName(), func(_ context.Context, id, ch string, msg json.RawMessage) (json.RawMessage, error) {
		calls.Add(1)
		if id == control.HostPluginID && ch == control.ChannelAutoInstall {
			return json.RawMessage("true"), nil
		}
		return msg, nil
	}, control.Options{InitialGeneration: 1, CheckRoot: func(root string, gen uint64) error {
		current := a
		if gen == 2 {
			current = b
		}
		if !dataroot.SamePath(current, root) {
			return control.ErrDataRootMismatch
		}
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	dial := func(root string, want error) net.Conn {
		t.Helper()
		c, err := control.Dial(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		c.SetDeadline(time.Now().Add(4 * time.Second))
		_, err = verifyPluginHost(ctx, c, control.ConnectHello{Version: control.ConnectVersion, DataRoot: root, Explicit: true}, "p", "mcp")
		if !errors.Is(err, want) {
			t.Fatalf("verify %q: %v, want %v", root, err, want)
		}
		c.SetDeadline(time.Now().Add(4 * time.Second))
		return c
	}
	send := func(c net.Conn, id string) control.Response {
		t.Helper()
		if err := json.NewEncoder(c).Encode(control.Request{PluginID: id, Channel: "mcp", Message: json.RawMessage("42")}); err != nil {
			t.Fatal(err)
		}
		var reply control.Response
		if err := json.NewDecoder(c).Decode(&reply); err != nil {
			t.Fatal(err)
		}
		return reply
	}
	unbound, err := control.Dial(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer unbound.Close()
	unbound.SetDeadline(time.Now().Add(2 * time.Second))
	if resp := send(unbound, "p"); resp.Error != "connect_hello_required" {
		t.Fatal(resp)
	}
	wrong := dial(b, control.ErrDataRootMismatch)
	_ = json.NewEncoder(wrong).Encode(control.Request{PluginID: "p", Channel: "mcp", Message: json.RawMessage("42")})
	if _, err := wrong.Read(make([]byte, 1)); err == nil {
		t.Fatal("host accepted traffic after root mismatch")
	}
	alias := a + string(filepath.Separator)
	if runtime.GOOS == "windows" {
		alias = strings.ToUpper(alias)
	}
	first := dial(alias, nil)
	if got := send(first, "p"); string(got.Message) != "42" {
		t.Fatal(got)
	}
	link := filepath.Join(t.TempDir(), "alias")
	if os.Symlink(a, link) == nil {
		dial(link, nil).Close()
	}
	if got := send(dial(a, nil), "different"); got.Error != "connect_target_mismatch" {
		t.Fatal(got)
	}
	srv.SetGeneration(2)
	dial(a, control.ErrDataRootMismatch)
	dial(b, nil).Close()
	srv.SetGeneration(3)
	if got := send(first, "p"); got.Error != control.ErrHostNotReady.Error() {
		t.Fatal(got)
	}
	dial(a, nil).Close()
	var ok bool
	if err := control.Call(ctx, control.HostPluginID, control.ChannelAutoInstall, control.AutoInstallRequest{Action: "status"}, &ok); err != nil || !ok {
		t.Fatalf("autoinstall: %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("forwarded %d messages", calls.Load())
	}
}

func TestPluginConnectLegacyCompatibility(t *testing.T) {
	root := t.TempDir()
	t.Setenv("REIMS_GO_DATA_ROOT", root)
	for _, tc := range []struct {
		dir      string
		explicit bool
		want     error
	}{
		{root, false, nil}, {t.TempDir(), true, control.ErrHostUpgrade}, {root, true, control.ErrHostUpgrade}, {t.TempDir(), false, control.ErrHostUpgrade},
	} {
		c, old := net.Pipe()
		done := make(chan bool, 1)
		go func() {
			defer old.Close()
			var req control.Request
			err := json.NewDecoder(old).Decode(&req)
			done <- err == nil && req.Hello != nil && req.Hello.DataRoot == tc.dir && req.Hello.Explicit == tc.explicit && len(req.Message) == 0 && req.PluginID == "p" && req.Channel == "mcp"
			_ = json.NewEncoder(old).Encode(control.Response{Error: control.LegacyMissingMessage})
		}()
		_, err := verifyPluginHost(t.Context(), c, control.ConnectHello{Version: control.ConnectVersion, DataRoot: tc.dir, Explicit: tc.explicit}, "p", "mcp")
		c.Close()
		if !<-done || !errors.Is(err, tc.want) {
			t.Fatalf("legacy explicit %v: got %v, want %v", tc.explicit, err, tc.want)
		}
	}
}

func TestPluginConnectRejectsIncompleteOrMixedAck(t *testing.T) {
	for _, resp := range []string{`{"ack":{"version":1}}`, `{"ack":{"version":1,"control_gen":0}}`, `{"ack":{"version":2,"control_gen":1}}`, `{"ack":{"version":1,"control_gen":1},"message":{}}`, `{"ack":{"version":1,"control_gen":1},"request_id":1}`} {
		client, server := net.Pipe()
		go func() {
			defer server.Close()
			var req control.Request
			_ = json.NewDecoder(server).Decode(&req)
			_, _ = server.Write([]byte(resp + "\n"))
		}()
		_, err := verifyPluginHost(t.Context(), client, control.ConnectHello{Version: 1, DataRoot: t.TempDir()}, "p", "mcp")
		client.Close()
		if !errors.Is(err, control.ErrHostUpgrade) {
			t.Fatal(resp, err)
		}
	}
}

func TestPluginConnectPreservesCoalescedFramesAfterAck(t *testing.T) {
	client, server := net.Pipe()
	go func() {
		defer server.Close()
		var req control.Request
		if err := json.NewDecoder(server).Decode(&req); err != nil {
			return
		}
		_, _ = server.Write([]byte("{\"ack\":{\"version\":1,\"control_gen\":1}}\n{\"message\":{\"jsonrpc\":\"2.0\",\"result\":\"ok\"}}\n"))
		var closeReq control.Request
		_ = json.NewDecoder(server).Decode(&closeReq)
	}()
	reader, err := verifyPluginHost(t.Context(), client, control.ConnectHello{Version: control.ConnectVersion, DataRoot: t.TempDir()}, "p", "mcp")
	if err != nil {
		client.Close()
		t.Fatalf("verifyPluginHost: %v", err)
	}
	var out, errOut strings.Builder
	if err := runPluginConnect(t.Context(), client, reader, strings.NewReader(""), &out, &errOut, "p", "mcp"); err != nil {
		t.Fatalf("runPluginConnect: %v", err)
	}
	if strings.TrimSpace(out.String()) != `{"jsonrpc":"2.0","result":"ok"}` {
		t.Fatalf("coalesced frame lost: out=%q err=%q", out.String(), errOut.String())
	}
}
