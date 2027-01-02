package sidecarproc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/pkg/pluginproto"
	"github.com/Nwflower/reims-go/pkg/pluginsdk"
)

func TestCancelBidirectional(t *testing.T) {
	for _, mode := range []string{"sdk", "host", "disconnect"} {
		t.Run(mode, func(t *testing.T) {
			a, z := net.Pipe()
			defer a.Close()
			defer z.Close()
			c := NewRPCConn(a, a)
			defer c.Close()
			s := pluginsdk.NewWithIO(z, z)
			entered, stopped := make(chan struct{}), make(chan struct{})
			block := func(ctx context.Context, _ json.RawMessage) (any, error) {
				close(entered)
				<-ctx.Done()
				close(stopped)
				return nil, ctx.Err()
			}
			s.Handle("test", block)
			c.Handle("host/console.batch", block)
			go s.Serve(t.Context())
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			result := make(chan error, 1)
			go func() {
				if mode == "host" {
					result <- c.Call(ctx, "test", nil, nil)
				} else {
					result <- s.CallHost(ctx, "host/console.batch", nil, nil)
				}
			}()
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("did not enter")
			}
			if mode == "disconnect" {
				z.Close()
			} else {
				cancel()
			}
			select {
			case <-stopped:
			case <-time.After(time.Second):
				t.Fatal("handler remained active")
			}
			select {
			case err := <-result:
				if err == nil || mode != "disconnect" && !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			case <-time.After(time.Second):
				t.Fatal("caller remained active")
			}
		})
	}
}

func TestOversizeResponseKeepsNextFrameIntact(t *testing.T) {
	a, z := net.Pipe()
	defer a.Close()
	defer z.Close()
	host, client := NewRPCConn(a, a), NewRPCConn(z, z)
	defer host.Close()
	defer client.Close()
	host.Handle("large", func(context.Context, json.RawMessage) (any, error) {
		return strings.Repeat("x", pluginproto.MaxRPCFrameBytes), nil
	})
	host.Handle("next", func(context.Context, json.RawMessage) (any, error) { return "complete", nil })
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var out string
	if err := client.Call(ctx, "large", nil, &out); err == nil || !strings.Contains(err.Error(), "frame limit") || out != "" {
		t.Fatal(err)
	}
	if err := client.Call(ctx, "next", nil, &out); err != nil || out != "complete" {
		t.Fatal(err)
	}
}

func TestCancelBlockedSDKWrite(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	s := pluginsdk.NewWithIO(a, a)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.CallHost(ctx, "host/console.batch", nil, nil) }()
	_ = b.SetReadDeadline(time.Now().Add(3 * time.Second))
	// Stop reading inside the header. The writer cannot complete a frame.
	var first [1]byte
	if _, err := b.Read(first[:]); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("caller blocked on pipe")
	}
	r := bufio.NewReader(io.MultiReader(bytes.NewReader(first[:]), b))
	for _, method := range []string{"host/console.batch", pluginproto.CancelRequest} {
		frame, err := pluginproto.ReadFrame(r)
		var env rpcEnvelope
		if err != nil || json.Unmarshal(frame, &env) != nil || env.Method != method {
			t.Fatalf("%s: %v %s", method, err, frame)
		}
	}
}

func TestInvalidIDBackpressureAllowsCancellation(t *testing.T) {
	for _, mode := range []string{"host", "sdk"} {
		t.Run(mode, func(t *testing.T) {
			a, z := net.Pipe()
			defer a.Close()
			defer z.Close()
			_ = z.SetDeadline(time.Now().Add(4 * time.Second))
			started, stopped := make(chan struct{}), make(chan struct{})
			block := func(ctx context.Context, _ json.RawMessage) (any, error) {
				close(started)
				<-ctx.Done()
				close(stopped)
				return nil, ctx.Err()
			}
			if mode == "host" {
				host := NewRPCConn(a, a)
				defer host.Close()
				host.Handle("block", block)
			} else {
				sdk := pluginsdk.NewWithIO(a, a)
				sdk.Handle("block", block)
				go sdk.Serve(t.Context())
			}
			send := func(raw string) {
				t.Helper()
				if err := pluginproto.WriteFrame(z, []byte(raw)); err != nil {
					t.Fatal(err)
				}
			}
			send(`{"jsonrpc":"2.0","method":"block","id":1}`)
			select {
			case <-started:
			case <-time.After(time.Second):
				t.Fatal("no request")
			}
			// Do not drain replies. Saturate even the host's 64-slot writer.
			for range 70 {
				send(`{"jsonrpc":"2.0","method":"invalid","id":null}`)
			}
			send(`{"jsonrpc":"2.0","method":"$/cancelRequest","params":{"id":1}}`)
			select {
			case <-stopped:
			case <-time.After(time.Second):
				t.Fatal("cancellation stuck behind invalid ID replies")
			}
			r := bufio.NewReader(z)
			var invalid, canceled bool
			for !invalid || !canceled {
				raw, err := pluginproto.ReadFrame(r)
				var env rpcEnvelope
				if err != nil || json.Unmarshal(raw, &env) != nil || env.Error == nil {
					t.Fatal(err, string(raw))
				}
				if string(env.ID) == "null" && env.Error.Code == -32600 {
					invalid = true
				}
				if string(env.ID) == "1" {
					canceled = true
				}
			}
		})
	}
}

func TestUnsupportedRequestIDIsIsolated(t *testing.T) {
	for _, mode := range []string{"host", "sdk"} {
		t.Run(mode, func(t *testing.T) {
			a, z := net.Pipe()
			defer a.Close()
			defer z.Close()
			_ = z.SetDeadline(time.Now().Add(4 * time.Second))
			entered, resume := make(chan struct{}), make(chan struct{})
			block := func(ctx context.Context, _ json.RawMessage) (any, error) {
				close(entered)
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-resume:
					return "original", nil
				}
			}
			next := func(context.Context, json.RawMessage) (any, error) { return "next", nil }
			if mode == "sdk" {
				sdk := pluginsdk.NewWithIO(a, a)
				sdk.Handle("block", block)
				sdk.Handle("next", next)
				go sdk.Serve(t.Context())
			} else {
				host := NewRPCConn(a, a)
				defer host.Close()
				host.Handle("block", block)
				host.Handle("next", next)
			}
			reader := bufio.NewReader(z)
			send := func(id, method string) {
				t.Helper()
				if err := pluginproto.WriteFrame(z, []byte(`{"jsonrpc":"2.0","id":`+id+`,"method":"`+method+`"}`)); err != nil {
					t.Fatal(err)
				}
			}
			read := func() rpcEnvelope {
				t.Helper()
				raw, err := pluginproto.ReadFrame(reader)
				var env rpcEnvelope
				if err != nil || json.Unmarshal(raw, &env) != nil {
					t.Fatal(err, string(raw))
				}
				return env
			}
			send("1", "block")
			select {
			case <-entered:
			case <-time.After(time.Second):
				t.Fatal("no request")
			}
			for _, id := range []string{"null", "1e2147483648"} {
				send(id, "next")
				if env := read(); string(env.ID) != "null" || env.Error == nil || env.Error.Code != -32600 {
					t.Fatal(id, env)
				}
			}
			send("2", "next")
			if env := read(); string(env.ID) != "2" || string(env.Result) != `"next"` {
				t.Fatal(env)
			}
			close(resume)
			if env := read(); string(env.ID) != "1" || string(env.Result) != `"original"` {
				t.Fatal(env)
			}
		})
	}
}
