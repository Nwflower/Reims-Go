package coreipc

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"runtime"
	"testing"
	"time"
)

func listenTest(t *testing.T, cfg Config) *Listener {
	t.Helper()
	l, err := cfg.Listen()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

func acceptOne(l *Listener) <-chan error {
	done := make(chan error, 1)
	go func() {
		c, err := l.Accept()
		if c != nil {
			c.Close()
			c.Wait()
		}
		done <- err
	}()
	return done
}

func TestRejectedPeer(t *testing.T) {
	var cfg Config
	if _, err := cfg.Listen(); !errors.Is(err, ErrAuth) {
		t.Fatal("zero secret accepted")
	}
	cfg.Token.Generate()
	cfg.Role = "core"
	for _, tc := range []string{"token", "role", "client pid", "server pid", "creation time"} {
		t.Run(tc, func(t *testing.T) {
			server, client := cfg, cfg
			client.Role = "cli"
			switch tc {
			case "token":
				client.Token.Generate()
			case "role":
				server.Expected.Role = "ui"
			case "client pid":
				server.Expected.PID = os.Getpid() + 1
			case "server pid":
				client.Expected.PID = os.Getpid() + 1
			case "creation time":
				server.Expected.CreateTime100ns = 1
			}
			l := listenTest(t, server)
			accepted := acceptOne(l)
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			c, err := client.Dial(ctx, l.Endpoint())
			if c != nil || !errors.Is(err, ErrAuth) {
				t.Fatalf("dial error %v", err)
			}
			if err = receive(t, accepted); !errors.Is(err, ErrAuth) {
				t.Fatalf("accept error %v", err)
			}
		})
	}
}

func stalledPeer(t *testing.T, l *Listener) (net.Conn, <-chan error) {
	t.Helper()
	done := acceptOne(l)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	raw, err := dialLocal(ctx, l.Endpoint())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	var h hello
	if _, err = io.ReadFull(raw, h[:]); err != nil || h[0] != Version {
		t.Fatal("invalid greeting", err)
	}
	return raw, done
}

func TestHandshakeTimeoutAndReuse(t *testing.T) {
	t.Parallel()
	var cfg Config
	cfg.Token.Generate()
	l := listenTest(t, cfg)
	start := time.Now()
	raw, done := stalledPeer(t, l)
	if err := receive(t, done); !errors.Is(err, ErrAuth) {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed < 4900*time.Millisecond || elapsed > 6*time.Second {
		t.Fatal(elapsed)
	}
	if n, err := raw.Read(make([]byte, 1)); n != 0 || err == nil {
		t.Fatal("stalled connection left open")
	}
	accepted := acceptOne(l)
	c, err := cfg.Dial(t.Context(), l.Endpoint())
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	c.Wait()
	if err = receive(t, accepted); err != nil {
		t.Fatal(err)
	}
}

func TestWrongVersionAndListenerClose(t *testing.T) {
	var cfg Config
	cfg.Token.Generate()
	l := listenTest(t, cfg)
	raw, done := stalledPeer(t, l)
	bad := hello{Version + 1}
	if _, err := raw.Write(bad[:]); err != nil {
		t.Fatal(err)
	}
	if err := receive(t, done); !errors.Is(err, ErrAuth) {
		t.Fatal(err)
	}
	if n, err := raw.Read(make([]byte, 64)); n != 0 || err == nil {
		t.Fatal("rejection echoed data")
	}
	_, pending := stalledPeer(t, l)
	blocked := acceptOne(l)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if receive(t, pending) == nil || receive(t, blocked) == nil {
		t.Fatal("accepted after close")
	}
}

func TestMalformedFrames(t *testing.T) {
	for _, h := range []FrameHeader{
		{magic, Version, Req, 0, 1, MaxFrameBytes + 1},
		{magic, Version + 1, Req, 0, 1, 1},
		{magic + 1, Version, Resp, 0, 1, 1},
		{magic, Version, Cancel, 0, 0, 0},
		{magic, Version, Ping, 0, 1, 1},
		{magic, Version, Req, more, 1, 1},
		{magic, Version, Req, failed, 1, 1},
		{magic, Version, Kind(77), 0, 1, 0},
	} {
		var b [headerBytes]byte
		h.encode(b[:])
		if _, err := readFrame(bytes.NewReader(b[:])); !errors.Is(err, ErrProtocol) {
			t.Fatalf("header %+v: %v", h, err)
		}
	}
	a, b := net.Pipe()
	c := newConn(a, Config{}, Peer{})
	defer b.Close()
	buf := make([]byte, headerBytes+1)
	FrameHeader{magic, Version, Resp, continuation, 1, 1}.encode(buf)
	if _, err := b.Write(buf); err != nil {
		t.Fatal(err)
	}
	receive(t, c.Closed())
	c.Wait()
}

func TestNativeBulk(t *testing.T) {
	server, client := pair(t, Config{Handle: echo}, Config{})
	if runtime.GOOS == "windows" && client.Peer().CreateTime100ns != server.Peer().CreateTime100ns {
		t.Fatal("peer filetimes differ")
	}
	payload := bytes.Repeat([]byte{0xfa}, 8<<20)
	var out []byte
	if err := client.Call(t.Context(), "file", payload, &out); err != nil || !bytes.Equal(payload, out) {
		t.Fatal("native large payload", err)
	}
	if err := client.Call(t.Context(), "file", make([]byte, 12<<20), nil); !errors.Is(err, ErrTooLarge) {
		t.Fatal("oversize request", err)
	}
	if err := client.Ping(t.Context()); err != nil {
		t.Fatal(err)
	}
}
