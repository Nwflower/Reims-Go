//go:build windows || unix

package control

import (
	"context"
	"encoding/json"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/plugin/sidecarproc"
	"github.com/Nwflower/reims-go/internal/service/vmuse"
)

func TestVMUseControlDispatch(t *testing.T) {
	prev := vmuse.Default.Enabled()
	vmuse.Default.SetEnabled(true)
	defer vmuse.Default.SetEnabled(prev)
	client, server := net.Pipe()
	defer client.Close()
	if err := client.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	host, peer := net.Pipe()
	defer host.Close()
	defer peer.Close()
	rpc := sidecarproc.NewRPCConn(host, host)
	defer rpc.Close()
	plugin := sidecarproc.NewRPCConn(peer, peer)
	defer plugin.Close()
	plugin.Handle("channel/private/message", func(_ context.Context, p json.RawMessage) (any, error) { return p, nil })
	s := &Server{gen: 42, options: Options{CheckRoot: func(string, uint64) error { return nil }}, handler: func(ctx context.Context, _, _ string, msg json.RawMessage) (json.RawMessage, error) {
		if gen, ok := SessionGenFrom(ctx); !ok || gen != 42 || SessionFrom(ctx) != "session" {
			t.Error("lost control session")
		}
		var result json.RawMessage
		err := rpc.Call(ctx, "channel/private/message", msg, &result)
		return result, err
	}}
	s.connWG.Add(1)
	go s.serveConn(t.Context(), &connState{conn: server, gen: 42}, "session")
	enc := json.NewEncoder(client)
	if err := enc.Encode(Request{Hello: &ConnectHello{Version: ConnectVersion, DataRoot: t.TempDir()}, PluginID: "private", Channel: "private"}); err != nil {
		t.Fatal(err)
	}
	var ack Response
	if err := json.NewDecoder(client).Decode(&ack); err != nil || ack.Ack == nil || ack.Ack.ControlGen != 42 {
		t.Fatal(err, ack)
	}
	for _, req := range []Request{{PluginID: "private", Channel: "private", Message: json.RawMessage(`{"text":"private"}`)}, {CloseInput: true}} {
		if err := enc.Encode(req); err != nil {
			t.Fatal(err)
		}
	}
	var resp Response
	if err := json.NewDecoder(client).Decode(&resp); err != nil || resp.Error != "" || !strings.Contains(string(resp.Message), "private") {
		t.Fatalf("dispatch: %+v %v", resp, err)
	}
	s.connWG.Wait()
	records := vmuse.Default.Recent(1)
	if len(records) != 1 || records[0].Method != "control.dispatch" || !records[0].OK {
		t.Fatal(records)
	}
	for _, stage := range []string{"control.dispatch", "sidecar.rpc"} {
		if _, ok := records[0].StagesUS[stage]; !ok {
			t.Fatalf("missing %s: %+v", stage, records)
		}
	}
	blob, _ := json.Marshal(records)
	if strings.Contains(string(blob), "private") {
		t.Fatal("channel data leaked")
	}
}

func TestVMUseControlPanic(t *testing.T) {
	prev := vmuse.Default.Enabled()
	vmuse.Default.SetEnabled(true)
	defer vmuse.Default.SetEnabled(prev)
	const secret = "private control payload"
	s := &Server{handler: func(context.Context, string, string, json.RawMessage) (json.RawMessage, error) { panic(secret) }}
	defer func() {
		if recover() != secret {
			t.Fatal("panic did not propagate")
		}
		recent := vmuse.Default.Recent(1)
		if len(recent) != 1 || recent[0].OK || recent[0].ErrorCode != "panic" || recent[0].Method != "control.dispatch" {
			t.Fatal(recent)
		}
		if _, ok := recent[0].StagesUS["control.dispatch"]; !ok {
			t.Fatal("missing dispatch span")
		}
	}()
	_, _ = s.dispatch(t.Context(), Request{})
}

func TestConnectIdleFirstFrameExpires(t *testing.T) {
	client, peer := net.Pipe()
	defer client.Close()
	s := &Server{}
	s.connWG.Add(1)
	go s.serveConn(t.Context(), &connState{conn: peer}, "")
	client.SetReadDeadline(time.Now().Add(8 * time.Second))
	if _, err := client.Read(make([]byte, 1)); err == nil || isReadTimeout(err) {
		t.Fatal("idle connection remained open", err)
	}
	s.connWG.Wait()
}
