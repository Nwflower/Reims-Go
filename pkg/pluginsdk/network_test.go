package pluginsdk

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/pkg/pluginproto"
)

type fakeNetworkProvider struct {
	attach []NetworkAttachRequest
	detach []NetworkDetachRequest
	err    error
}

func (p *fakeNetworkProvider) Attach(_ context.Context, req NetworkAttachRequest) error {
	p.attach = append(p.attach, req)
	return p.err
}

func (p *fakeNetworkProvider) Detach(_ context.Context, req NetworkDetachRequest) error {
	p.detach = append(p.detach, req)
	return p.err
}

func callHandler(t *testing.T, s *Server, method string, params any) (any, error) {
	t.Helper()
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	h := s.handlers[method]
	s.mu.Unlock()
	if h == nil {
		t.Fatalf("%s is not registered", method)
	}
	return h(context.Background(), raw)
}

func TestHandleNetworkProviderRoutesAttachAndDetach(t *testing.T) {
	s := NewWithIO(strings.NewReader(""), io.Discard)
	p := &fakeNetworkProvider{}
	s.HandleNetworkProvider(p)
	ref := pluginproto.VMRef{DriverID: "builtin.driver.reims-macos", Name: "Lab"}
	res, err := callHandler(t, s, pluginproto.NetworkAttachMethod, NetworkAttachRequest{
		ProviderID: "socks", Ref: ref, Transport: pluginproto.NetworkTransportQEMUStream,
		SocketPath: `C:\vms\Lab\uplink.sock`, GuestMAC: "52:54:00:12:34:56",
	})
	if err != nil {
		t.Fatalf("attach: %v", err)
	}
	if got, ok := res.(pluginproto.NetworkAttachResult); !ok || !got.Listening {
		t.Fatalf("attach result = %#v", res)
	}
	if _, err := callHandler(t, s, pluginproto.NetworkDetachMethod, NetworkDetachRequest{ProviderID: "socks", Ref: ref}); err != nil {
		t.Fatalf("detach: %v", err)
	}
	if len(p.attach) != 1 || p.attach[0].GuestMAC != "52:54:00:12:34:56" || len(p.detach) != 1 || p.detach[0].Ref != ref {
		t.Fatalf("provider calls attach=%+v detach=%+v", p.attach, p.detach)
	}
}

func TestHandleNetworkProviderRejectsUnknownTransportAndReportsFailure(t *testing.T) {
	s := NewWithIO(strings.NewReader(""), io.Discard)
	p := &fakeNetworkProvider{}
	s.HandleNetworkProvider(p)
	req := NetworkAttachRequest{ProviderID: "socks", Ref: pluginproto.VMRef{Name: "Lab"}, Transport: "tcp", SocketPath: "x.sock"}
	if _, err := callHandler(t, s, pluginproto.NetworkAttachMethod, req); err == nil || len(p.attach) != 0 {
		t.Fatalf("an unknown transport must be refused before the provider runs: err=%v calls=%d", err, len(p.attach))
	}
	req.Transport = pluginproto.NetworkTransportQEMUStream
	p.err = errors.New("upstream proxy unreachable")
	if _, err := callHandler(t, s, pluginproto.NetworkAttachMethod, req); err == nil || !strings.Contains(err.Error(), "unreachable") {
		t.Fatalf("provider failure = %v", err)
	}
}

func TestNetworkFramesRoundTripAndRejectBadLengths(t *testing.T) {
	frame := bytes.Repeat([]byte{0xab}, 60)
	var wire bytes.Buffer
	if err := WriteNetworkFrame(&wire, frame); err != nil {
		t.Fatal(err)
	}
	if got := binary.BigEndian.Uint32(wire.Bytes()[:4]); got != 60 {
		t.Fatalf("length prefix = %d", got)
	}
	got, err := ReadNetworkFrame(&wire, nil)
	if err != nil || !bytes.Equal(got, frame) {
		t.Fatalf("read = %x, %v", got, err)
	}
	if err := WriteNetworkFrame(io.Discard, make([]byte, 13)); !errors.Is(err, ErrNetworkFrame) {
		t.Fatalf("short frame write = %v", err)
	}
	if err := WriteNetworkFrame(io.Discard, make([]byte, pluginproto.MaxNetworkFrameBytes+1)); !errors.Is(err, ErrNetworkFrame) {
		t.Fatalf("long frame write = %v", err)
	}
	var huge [4]byte
	binary.BigEndian.PutUint32(huge[:], pluginproto.MaxNetworkFrameBytes+1)
	if _, err := ReadNetworkFrame(bytes.NewReader(huge[:]), nil); !errors.Is(err, ErrNetworkFrame) {
		t.Fatalf("long frame read = %v", err)
	}
	truncated := append(append([]byte{}, 0, 0, 0, 20), make([]byte, 5)...)
	if _, err := ReadNetworkFrame(bytes.NewReader(truncated), nil); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("truncated frame read = %v", err)
	}
}
