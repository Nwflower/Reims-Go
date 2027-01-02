package androiddriver

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Version queries an explicitly selected smart socket. Direct adbd has no
// host server version and negotiates its protocol in Connect instead.
func (a *ADBClient) Version(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	c, err := adbDial(ctx, a.ServerAddr)
	if err != nil {
		return "", err
	}
	defer c.Close()
	if err = adbRequest(c, "host:version"); err != nil {
		return "", adbError(ctx, err)
	}
	v, err := adbString(c)
	return v, adbError(ctx, err)
}

func syncSend(w io.Writer, cmd string, n uint32, data []byte) error {
	var h [8]byte
	copy(h[:], cmd)
	binary.LittleEndian.PutUint32(h[4:], n)
	if _, err := w.Write(h[:]); err != nil {
		return err
	}
	if len(data) == 0 {
		return nil
	}
	_, err := w.Write(data)
	return err
}

func syncReply(r io.Reader, want string) error {
	var h [8]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return err
	}
	n := binary.LittleEndian.Uint32(h[4:])
	if string(h[:4]) == "FAIL" && n <= 65536 {
		msg := make([]byte, n)
		if _, err := io.ReadFull(r, msg); err != nil {
			return err
		}
		return fmt.Errorf("ADB sync: %s", msg)
	}
	if string(h[:4]) != want || want == "OKAY" && n != 0 {
		return fmt.Errorf("unexpected ADB sync reply %q", h[:4])
	}
	return nil
}

// Push streams one regular file, then verifies the remote size via SYNC v1.
func (a *ADBClient) Push(ctx context.Context, serial, local, remote string) error {
	if a.ExePath != "" {
		_, err := a.run(ctx, "-s", serial, "push", local, remote)
		return err
	}
	if !strings.HasPrefix(remote, "/") || strings.ContainsRune(remote, 0) || len(remote) > 1018 {
		return errors.New("invalid ADB destination")
	}
	f, err := os.Open(local)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Size() > 1<<32-1 {
		return errors.New("ADB sync v1 requires a regular file smaller than 4 GiB")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	s, err := a.open(ctx, serial, "sync:")
	if err != nil {
		return err
	}
	defer s.Close()
	return adbError(ctx, pushSync(s, f, remote, st))
}

func pushSync(s io.ReadWriter, f io.Reader, remote string, st os.FileInfo) error {
	dest := []byte(remote + ",33188") // regular file 0644 in decimal
	if err := syncSend(s, "SEND", uint32(len(dest)), dest); err != nil {
		return err
	}
	buf := make([]byte, 64<<10)
	for left := st.Size(); left > 0; {
		n, err := io.ReadFull(f, buf[:min(left, int64(len(buf)))])
		if err != nil {
			return err
		}
		if err := syncSend(s, "DATA", uint32(n), buf[:n]); err != nil {
			return err
		}
		left -= int64(n)
	}
	if err := syncSend(s, "DONE", uint32(st.ModTime().Unix()), nil); err != nil {
		return err
	}
	if err := syncReply(s, "OKAY"); err != nil {
		return err
	}
	if err := syncSend(s, "STAT", uint32(len(remote)), []byte(remote)); err != nil {
		return err
	}
	var h [16]byte
	if _, err := io.ReadFull(s, h[:]); err != nil {
		return err
	}
	if string(h[:4]) != "STAT" || binary.LittleEndian.Uint32(h[4:])&0170000 != 0100000 || int64(binary.LittleEndian.Uint32(h[8:])) != st.Size() {
		return errors.New("ADB STAT did not confirm pushed file")
	}
	return syncSend(s, "QUIT", 0, nil)
}

// Forward owns a loopback listener until Close or context cancellation.
// An explicitly configured server manages its own corresponding forwarding rule.
func (a *ADBClient) Forward(ctx context.Context, serial string, local, remote int) (io.Closer, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if local < 1 || local > 65535 || remote < 1 || remote > 65535 || serial == "" || strings.ContainsAny(serial, ";\x00\r\n") {
		return nil, errors.New("invalid ADB forward")
	}
	src, dst := "tcp:"+strconv.Itoa(local), "tcp:"+strconv.Itoa(remote)
	if a.ServerAddr != "" || a.ExePath != "" {
		if err := a.forwardRule(ctx, serial, src, dst); err != nil {
			return nil, err
		}
		closer := &adbRule{remove: func() error { return a.forwardRule(context.Background(), serial, src, "") }}
		closer.stop = context.AfterFunc(ctx, func() { closer.once() })
		return closer, nil
	}
	if !isADBLoopback(serial) {
		return nil, errors.New("invalid adbd loopback endpoint")
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(local))
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	go func() {
		defer close(done)
		defer stop()
		var wg sync.WaitGroup
		defer wg.Wait()
		defer cancel()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Go(func() {
				defer conn.Close()
				defer context.AfterFunc(ctx, func() { conn.Close() })()
				stream, err := a.open(ctx, serial, dst)
				if err != nil {
					return
				}
				defer stream.Close()
				copied := make(chan struct{})
				go func() { defer close(copied); _, _ = io.Copy(stream, conn); stream.Close() }()
				_, _ = io.Copy(conn, stream)
				conn.Close()
				<-copied
			})
		}
	}()
	return &adbRule{remove: func() error { cancel(); <-done; return nil }}, nil
}

func (a *ADBClient) forwardRule(ctx context.Context, serial, src, dst string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if a.ExePath != "" {
		args := []string{"--no-rebind", src, dst}
		if dst == "" {
			args = []string{"--remove", src}
		}
		_, err := a.run(ctx, append([]string{"-s", serial, "forward"}, args...)...)
		return err
	}
	c, err := adbDial(ctx, a.ServerAddr)
	if err != nil {
		return err
	}
	defer c.Close()
	operation := "forward:norebind:" + src + ";" + dst
	if dst == "" {
		operation = "killforward:" + src
	}
	if err = adbRequest(c, "host-serial:"+serial+":"+operation); err == nil {
		err = adbStatus(c)
	}
	return adbError(ctx, err)
}

type adbRule struct {
	remove func() error
	stop   func() bool
	mu     sync.Once
	err    error
}

func (r *adbRule) once() error { r.mu.Do(func() { r.err = r.remove() }); return r.err }
func (r *adbRule) Close() error {
	if r.stop != nil {
		r.stop()
	}
	return r.once()
}

// InteractiveShell is used by the terminal subprocess. Its stdin belongs to
// that process and may stay blocked until the terminal exits.
func (a *ADBClient) InteractiveShell(ctx context.Context, serial string, in io.Reader, out io.Writer) error {
	s, err := a.open(ctx, serial, "shell:")
	if err != nil {
		return err
	}
	defer s.Close()
	go func() { _, _ = io.Copy(s, in); s.Close() }()
	_, err = io.Copy(out, s)
	return adbError(ctx, err)
}
