package androiddriver

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
)

// One logical stream per connection keeps cancellation and teardown local to
// the operation. Use the original checksum protocol (no delayed ACK feature).
const (
	adbVersion = 0x01000000
	adbMax     = 4096
	localID    = 1
)

type adbPacket struct {
	command    string
	arg0, arg1 uint32
	data       []byte
}

func adbChecksum(data []byte) uint32 {
	var n uint32
	for _, b := range data {
		n += uint32(b)
	}
	return n
}

func (p adbPacket) write(w io.Writer) error {
	var h [24]byte
	copy(h[:], p.command)
	le := binary.LittleEndian
	le.PutUint32(h[4:], p.arg0)
	le.PutUint32(h[8:], p.arg1)
	le.PutUint32(h[12:], uint32(len(p.data)))
	le.PutUint32(h[16:], adbChecksum(p.data))
	le.PutUint32(h[20:], ^le.Uint32(h[:]))
	if _, err := w.Write(h[:]); err != nil {
		return err
	}
	if len(p.data) == 0 {
		return nil
	}
	_, err := w.Write(p.data)
	return err
}

func readADBPacket(r io.Reader) (adbPacket, error) {
	var h [24]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return adbPacket{}, err
	}
	le := binary.LittleEndian
	n := le.Uint32(h[12:])
	if n > adbMax || le.Uint32(h[20:]) != ^le.Uint32(h[:]) {
		return adbPacket{}, errors.New("invalid ADB packet header")
	}
	p := adbPacket{string(h[:4]), le.Uint32(h[4:]), le.Uint32(h[8:]), make([]byte, n)}
	if _, err := io.ReadFull(r, p.data); err != nil {
		return adbPacket{}, err
	}
	if adbChecksum(p.data) != le.Uint32(h[16:]) {
		return adbPacket{}, errors.New("bad ADB checksum")
	}
	return p, nil
}

type adbConn struct {
	net.Conn
	stop func() bool
}

func (c *adbConn) Close() error { c.stop(); return c.Conn.Close() }

func isADBLoopback(addr string) bool {
	ap, err := netip.ParseAddrPort(addr)
	return err == nil && ap.Addr().IsLoopback() && ap.Port() != 0
}

func adbDial(ctx context.Context, addr string) (*adbConn, error) {
	if !isADBLoopback(addr) {
		return nil, errors.New("ADB requires a numeric loopback address and port")
	}
	conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	return &adbConn{conn, context.AfterFunc(ctx, func() { conn.Close() })}, nil
}

func adbError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// A single reader dispatches acknowledgements even while a shell is accepting
// input. A WRTE is acknowledged once Read takes ownership of its payload.
type adbStream struct {
	conn     *adbConn
	remote   uint32
	maxWrite int
	mu       sync.Mutex
	ack      chan struct{}
	data     chan []byte
	done     chan struct{}
	err      error
	pending  []byte
}

func (s *adbStream) send(cmd string, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return (adbPacket{cmd, localID, s.remote, data}).write(s.conn)
}

func (s *adbStream) receive() {
	defer close(s.done)
	defer s.conn.Close()
	for {
		p, err := readADBPacket(s.conn)
		if err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			s.err = err
			return
		}
		if p.arg1 != localID || p.arg0 != s.remote {
			s.err = errors.New("wrong ADB stream ID")
			return
		}
		switch p.command {
		case "OKAY":
			select {
			case s.ack <- struct{}{}:
			default:
				s.err = errors.New("duplicate ADB acknowledgement")
				return
			}
		case "WRTE":
			select {
			case s.data <- p.data:
			default:
				s.err = errors.New("unexpected ADB write")
				return
			}
		case "CLSE":
			_ = s.send("CLSE", nil)
			s.err = io.EOF
			return
		default:
			s.err = fmt.Errorf("unexpected ADB command %q", p.command)
			return
		}
	}
}

func (s *adbStream) Read(p []byte) (int, error) {
	for len(s.pending) == 0 {
		select {
		case s.pending = <-s.data:
		case <-s.done:
			select {
			case s.pending = <-s.data:
			default:
				return 0, s.err
			}
		}
		if err := s.send("OKAY", nil); err != nil && len(s.pending) == 0 {
			return 0, err
		}
	}
	n := copy(p, s.pending)
	s.pending = s.pending[n:]
	return n, nil
}

func (s *adbStream) Write(p []byte) (int, error) {
	n := 0
	for len(p) > 0 {
		k := min(len(p), s.maxWrite)
		if err := s.send("WRTE", p[:k]); err != nil {
			return n, err
		}
		select {
		case <-s.ack:
		case <-s.done:
			// The peer may close immediately after acknowledging SYNC QUIT.
			select {
			case <-s.ack:
			default:
				return n, s.err
			}
		}
		n += k
		p = p[k:]
	}
	return n, nil
}

func (s *adbStream) Close() error {
	select {
	case <-s.done:
		return nil
	default:
	}
	_ = s.conn.SetWriteDeadline(time.Now().Add(250 * time.Millisecond))
	_ = s.send("CLSE", nil)
	_ = s.conn.Close()
	<-s.done
	return nil
}

func directADB(c *adbConn, service string) (io.ReadWriteCloser, error) {
	if err := (adbPacket{"CNXN", adbVersion, adbMax, []byte("host::\x00")}).write(c); err != nil {
		return nil, err
	}
	p, err := readADBPacket(c)
	if err != nil {
		return nil, err
	}
	if p.command == "AUTH" {
		return nil, errors.New("adbd requires authentication, configure an authorized ADB server or executable")
	}
	if p.command != "CNXN" || p.arg0 < adbVersion || p.arg1 == 0 {
		return nil, errors.New("invalid ADB handshake")
	}
	if service == "" {
		return c, nil
	}
	limit := int(min(p.arg1, uint32(adbMax)))
	if len(service)+1 > limit {
		return nil, errors.New("ADB service name too long")
	}
	s := &adbStream{conn: c, maxWrite: limit, ack: make(chan struct{}, 1), data: make(chan []byte, 1), done: make(chan struct{})}
	if err := s.send("OPEN", []byte(service+"\x00")); err != nil {
		return nil, err
	}
	reply, err := readADBPacket(c)
	if err != nil {
		return nil, err
	}
	if reply.command != "OKAY" || reply.arg0 == 0 || reply.arg1 != localID {
		return nil, fmt.Errorf("ADB OPEN rejected (%s)", reply.command)
	}
	s.remote = reply.arg0
	go s.receive()
	return s, nil
}

func adbString(r io.Reader) (string, error) {
	var h [4]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return "", err
	}
	n, err := strconv.ParseUint(string(h[:]), 16, 16)
	if err != nil {
		return "", err
	}
	buf := make([]byte, n)
	_, err = io.ReadFull(r, buf)
	return string(buf), err
}

func adbStatus(r io.Reader) error {
	var status [4]byte
	if _, err := io.ReadFull(r, status[:]); err != nil {
		return err
	}
	switch string(status[:]) {
	case "OKAY":
		return nil
	case "FAIL":
		msg, err := adbString(r)
		if err != nil {
			return err
		}
		return fmt.Errorf("ADB server: %s", msg)
	default:
		return fmt.Errorf("invalid ADB status %q", status)
	}
}

func adbRequest(c io.ReadWriter, req string) error {
	if len(req) > 65535 {
		return errors.New("ADB request too long")
	}
	if _, err := fmt.Fprintf(c, "%04x%s", len(req), req); err != nil {
		return err
	}
	return adbStatus(c)
}

func (a *ADBClient) open(ctx context.Context, serial, service string) (io.ReadWriteCloser, error) {
	if serial == "" || strings.ContainsAny(serial+service, "\r\x00") || strings.ContainsAny(serial, "\n;") {
		return nil, errors.New("invalid ADB target or service")
	}
	addr := a.ServerAddr
	if addr == "" {
		addr = serial
	}
	c, err := adbDial(ctx, addr)
	if err != nil {
		return nil, err
	}
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	var stream io.ReadWriteCloser = c
	if a.ServerAddr == "" {
		stream, err = directADB(c, service)
	} else if service == "" {
		if err = adbRequest(c, "host:connect:"+serial); err == nil {
			var msg string
			msg, err = adbString(c)
			if err == nil && !strings.HasPrefix(msg, "connected to ") && !strings.HasPrefix(msg, "already connected to ") {
				err = fmt.Errorf("ADB connect: %s", msg)
			}
		}
	} else if err = adbRequest(c, "host:transport:"+serial); err == nil {
		err = adbRequest(c, service)
	}
	if err != nil {
		c.Close()
		return nil, adbError(ctx, err)
	}
	_ = c.SetDeadline(time.Time{})
	return stream, nil
}
