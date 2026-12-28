package androiddriver

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func adbFixture(t *testing.T, handlers ...func(net.Conn) error) string {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, handle := range handlers {
			c, err := ln.Accept()
			if err != nil {
				t.Error(err)
				return
			}
			c.SetDeadline(time.Now().Add(5 * time.Second))
			err = handle(c)
			c.Close()
			if err != nil {
				t.Error(err)
				return
			}
		}
	}()
	t.Cleanup(func() { ln.Close(); <-done })
	return ln.Addr().String()
}

func expectADB(c net.Conn, cmd string) ([]byte, error) {
	p, err := readADBPacket(c)
	if err != nil {
		return nil, err
	}
	if p.command != cmd {
		return nil, fmt.Errorf("got %s, want %s", p.command, cmd)
	}
	return p.data, nil
}

func mockADBD(service string, run func(net.Conn) error) func(net.Conn) error {
	return func(c net.Conn) error {
		p, err := readADBPacket(c)
		if err != nil || p.command != "CNXN" || p.arg0 != 0x01000000 || p.arg1 != 4096 || string(p.data) != "host::\x00" {
			return fmt.Errorf("CNXN %+v %v", p, err)
		}
		if err := (adbPacket{"CNXN", adbVersion, 1024, []byte("device::\x00")}).write(c); err != nil {
			return err
		}
		if service != "" {
			d, err := expectADB(c, "OPEN")
			if err != nil || string(d) != service+"\x00" {
				return fmt.Errorf("OPEN %q: %v", d, err)
			}
			if err := (adbPacket{"OKAY", 9, 1, nil}).write(c); err != nil {
				return err
			}
		}
		if run != nil {
			return run(c)
		}
		_, err = io.Copy(io.Discard, c)
		return err
	}
}

func guestWrite(c net.Conn, data []byte) error {
	if err := (adbPacket{"WRTE", 9, 1, data}).write(c); err != nil {
		return err
	}
	_, err := expectADB(c, "OKAY")
	return err
}

func guestClose(c net.Conn) error {
	if err := (adbPacket{"CLSE", 9, 1, nil}).write(c); err != nil {
		return err
	}
	_, err := expectADB(c, "CLSE")
	return err
}

func TestDirectADB(t *testing.T) {
	a := (Options{}).NewDriver().ADB()
	serial := adbFixture(t, mockADBD("", nil), mockADBD("shell:getprop foo", func(c net.Conn) error {
		for _, s := range []string{"A", "ndroid\r\n"} {
			if err := guestWrite(c, []byte(s)); err != nil {
				return err
			}
		}
		return guestClose(c)
	}))
	if _, err := a.Connect(t.Context(), serial); err != nil {
		t.Fatal(err)
	}
	if got, err := a.Shell(t.Context(), serial, "getprop", "foo"); err != nil || got != "Android" {
		t.Fatalf("%q %v", got, err)
	}
	if err := a.KillServer(t.Context()); err != nil {
		t.Fatal(err)
	}
}

type guestSync struct {
	net.Conn
	pending []byte
}

func (g *guestSync) Read(buf []byte) (int, error) {
	if len(g.pending) == 0 {
		d, err := expectADB(g.Conn, "WRTE")
		if err != nil {
			return 0, err
		}
		if len(d) > 1024 {
			return 0, errors.New("exceeded negotiated payload")
		}
		if err := (adbPacket{"OKAY", 9, 1, nil}).write(g.Conn); err != nil {
			return 0, err
		}
		g.pending = d
	}
	n := copy(buf, g.pending)
	g.pending = g.pending[n:]
	return n, nil
}
func (g *guestSync) record(cmd string) ([]byte, error) {
	var h [8]byte
	if _, err := io.ReadFull(g, h[:]); err != nil {
		return nil, err
	}
	if string(h[:4]) != cmd {
		return nil, fmt.Errorf("got %q, want %q", h[:4], cmd)
	}
	if cmd == "DONE" {
		return nil, nil
	}
	n := binary.LittleEndian.Uint32(h[4:])
	if n > 65536 {
		return nil, errors.New("oversized sync record")
	}
	d := make([]byte, n)
	_, err := io.ReadFull(g, d)
	return d, err
}

func TestADBSyncPush(t *testing.T) {
	data := bytes.Repeat([]byte("abc"), 50000)
	src := filepath.Join(t.TempDir(), "test.apk")
	if err := os.WriteFile(src, data, 0600); err != nil {
		t.Fatal(err)
	}
	for _, fail := range []bool{false, true} {
		serial := adbFixture(t, mockADBD("sync:", func(c net.Conn) error {
			g := &guestSync{Conn: c}
			if d, err := g.record("SEND"); err != nil || string(d) != "/tmp/p,33188" {
				return fmt.Errorf("SEND %q %v", d, err)
			}
			var got []byte
			for len(got) < len(data) {
				d, err := g.record("DATA")
				if err != nil {
					return err
				}
				got = append(got, d...)
			}
			if !bytes.Equal(got, data) {
				return errors.New("bad payload")
			}
			if _, err := g.record("DONE"); err != nil {
				return err
			}
			if fail {
				return guestWrite(c, []byte("FAIL\x04\x00\x00\x00full"))
			}
			if err := guestWrite(c, []byte("OKAY\x00\x00\x00\x00")); err != nil {
				return err
			}
			if d, err := g.record("STAT"); err != nil || string(d) != "/tmp/p" {
				return fmt.Errorf("STAT %q %v", d, err)
			}
			var stat [16]byte
			copy(stat[:], "STAT")
			binary.LittleEndian.PutUint32(stat[4:], 0100644)
			binary.LittleEndian.PutUint32(stat[8:], uint32(len(data)))
			if err := guestWrite(c, stat[:]); err != nil {
				return err
			}
			if _, err := g.record("QUIT"); err != nil {
				return err
			}
			_, err := expectADB(c, "CLSE")
			return err
		}))
		err := (&ADBClient{}).Push(t.Context(), serial, src, "/tmp/p")
		if fail && (err == nil || !strings.Contains(err.Error(), "full")) || !fail && err != nil {
			t.Fatalf("fail=%v err=%v", fail, err)
		}
	}
}

func mockHost(req, resp string) func(net.Conn) error {
	return func(c net.Conn) error {
		for _, s := range strings.Split(req, "|") {
			got, err := adbString(c)
			if err != nil || got != s {
				return fmt.Errorf("got %q, want %q: %v", got, s, err)
			}
			if _, err = io.WriteString(c, "OKAY"); err != nil {
				return err
			}
		}
		_, err := io.WriteString(c, resp)
		return err
	}
}

func TestADBServer(t *testing.T) {
	a := ADBClient{ServerAddr: adbFixture(t, mockHost("host:version", "00040029"), mockHost("host:transport:vm|shell:id", "user"),
		mockHost("host-serial:vm:forward:norebind:tcp:4321;tcp:80", "OKAY"), mockHost("host-serial:vm:killforward:tcp:4321", "OKAY"),
		func(c net.Conn) error {
			if _, err := adbString(c); err != nil {
				return err
			}
			_, err := io.WriteString(c, "FAIL0004oops")
			return err
		})}
	if v, err := a.Version(t.Context()); err != nil || v != "0029" {
		t.Fatalf("%s %v", v, err)
	}
	if v, err := a.Shell(t.Context(), "vm", "id"); err != nil || v != "user" {
		t.Fatalf("%s %v", v, err)
	}
	r, err := a.Forward(t.Context(), "vm", 4321, 80)
	if err != nil {
		t.Fatal(err)
	}
	if err = r.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = a.Shell(t.Context(), "vm", "id"); err == nil || !strings.Contains(err.Error(), "oops") {
		t.Fatal(err)
	}
}

func TestADBDeadlineAndAuth(t *testing.T) {
	for _, auth := range []bool{false, true} {
		serial := adbFixture(t, func(c net.Conn) error {
			if _, err := expectADB(c, "CNXN"); err != nil {
				return err
			}
			if auth {
				return (adbPacket{"AUTH", 1, 0, nil}).write(c)
			}
			_, err := io.Copy(io.Discard, c)
			return err
		})
		ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
		_, err := (&ADBClient{}).Connect(ctx, serial)
		cancel()
		if err == nil || auth && !strings.Contains(err.Error(), "authentication") || !auth && !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
	}
}

func TestDirectForward(t *testing.T) {
	serial := adbFixture(t, mockADBD("tcp:80", func(c net.Conn) error {
		d, err := expectADB(c, "WRTE")
		if err != nil || string(d) != "ping" {
			return fmt.Errorf("%q %v", d, err)
		}
		if err := (adbPacket{"OKAY", 9, 1, nil}).write(c); err != nil {
			return err
		}
		if err := guestWrite(c, []byte("pong")); err != nil {
			return err
		}
		return guestClose(c)
	}))
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().(*net.TCPAddr)
	ln.Close()
	r, err := (&ADBClient{}).Forward(t.Context(), serial, addr.Port, 80)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	conn, err := net.Dial("tcp", addr.String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(3 * time.Second))
	_, _ = conn.Write([]byte("ping"))
	b, err := io.ReadAll(conn)
	if err != nil || string(b) != "pong" {
		t.Fatalf("%q %v", b, err)
	}
}

func TestADBBoundsAndExplicitOverride(t *testing.T) {
	a := (&Options{ADBExecutable: filepath.Join(t.TempDir(), "missing")}).NewDriver().ADB()
	if _, err := a.Connect(t.Context(), "127.0.0.1:5555"); err == nil || !strings.Contains(err.Error(), "configured adb") {
		t.Fatal(err)
	}
	if _, err := (&ADBClient{}).Connect(t.Context(), "192.0.2.1:5555"); err == nil {
		t.Fatal("allowed nonlocal address")
	}
	var b bytes.Buffer
	if err := (adbPacket{"WRTE", 9, 1, []byte("data")}).write(&b); err != nil {
		t.Fatal(err)
	}
	for _, i := range []int{13, 16, 20, 24} {
		p := bytes.Clone(b.Bytes())
		p[i] ^= 0xff
		if _, err := readADBPacket(bytes.NewReader(p)); err == nil {
			t.Fatalf("accepted damaged packet at %d", i)
		}
	}
}

func TestADBShellCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	addr := adbFixture(t, mockADBD("shell:wait", func(c net.Conn) error {
		if err := guestWrite(c, []byte("started")); err != nil {
			return err
		}
		cancel()
		_, err := io.Copy(io.Discard, c)
		return err
	}))
	if _, err := (&ADBClient{}).Shell(ctx, addr, "wait"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
