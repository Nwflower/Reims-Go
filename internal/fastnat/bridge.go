package fastnat

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

const (
	streamBufSize   = 256 * 1024
	outboundQueueSz = 512
)

// Bridge exposes a pure-Go gVisor NAT stack over an AF_UNIX socket speaking
// QEMU's `-netdev stream` 4-byte length-prefixed Ethernet protocol.
type Bridge struct {
	cfg    Config
	ln     net.Listener
	nat    *natStack
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	wg     sync.WaitGroup

	mu            sync.Mutex
	activeConn    net.Conn
	closed        bool
	hasActiveConn atomic.Bool

	outboundCh chan []byte
}

// New validates cfg, creates the AF_UNIX listener and embedded gVisor stack,
// and starts serving QEMU connections until ctx is canceled or Close is called.
func New(ctx context.Context, cfg Config) (*Bridge, error) {
	norm, err := cfg.normalized()
	if err != nil {
		return nil, err
	}
	if norm.SocketPath == "" {
		return nil, errors.New("fastnat: SocketPath is required")
	}
	if err := os.MkdirAll(filepath.Dir(norm.SocketPath), 0o755); err != nil {
		return nil, fmt.Errorf("fastnat: create socket dir: %w", err)
	}
	if err := prepareUnixSocketPath(norm.SocketPath); err != nil {
		return nil, err
	}

	ln, err := net.Listen("unix", norm.SocketPath)
	if err != nil {
		return nil, fmt.Errorf("fastnat: listen unix %q: %w", norm.SocketPath, err)
	}
	_ = os.Chmod(norm.SocketPath, 0o600)

	bCtx, cancel := context.WithCancel(ctx)
	nat, err := newNATStack(bCtx, norm)
	if err != nil {
		cancel()
		_ = ln.Close()
		_ = os.Remove(norm.SocketPath)
		return nil, err
	}

	b := &Bridge{
		cfg:        norm,
		ln:         ln,
		nat:        nat,
		ctx:        bCtx,
		cancel:     cancel,
		done:       make(chan struct{}),
		outboundCh: make(chan []byte, outboundQueueSz),
	}

	b.wg.Add(2)
	go b.pumpStackOutbound()
	go b.acceptLoop()
	go func() {
		b.wg.Wait()
		close(b.done)
	}()
	go func() {
		<-bCtx.Done()
		_ = b.Close()
	}()
	return b, nil
}

// SocketPath returns the AF_UNIX socket path bound by this Bridge.
func (b *Bridge) SocketPath() string { return b.cfg.SocketPath }

// Done is closed once the Bridge and all background loops have stopped.
func (b *Bridge) Done() <-chan struct{} { return b.done }

// Stats returns a point-in-time snapshot of traffic counters.
func (b *Bridge) Stats() Stats { return b.nat.stats() }

// Close shuts down the listener, active QEMU connection, and gVisor stack in
// strict order: cancel -> ln.Close -> conn.Close -> wg.Wait -> stack.Close.
func (b *Bridge) Close() error {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		<-b.done
		return nil
	}
	b.closed = true
	conn := b.activeConn
	b.activeConn = nil
	b.mu.Unlock()

	b.cancel()
	lnErr := b.ln.Close()
	if conn != nil {
		_ = conn.Close()
	}
	b.wg.Wait()
	b.nat.close()
	_ = os.Remove(b.cfg.SocketPath)
	if isClosedErr(lnErr) {
		return nil
	}
	return lnErr
}

func (b *Bridge) pumpStackOutbound() {
	defer b.wg.Done()
	for {
		frame, ok := b.nat.readOutboundFrame(b.ctx)
		if !ok {
			return
		}
		b.enqueueOutbound(frame)
	}
}

func (b *Bridge) enqueueOutbound(frame []byte) {
	if !b.hasActiveConn.Load() {
		b.nat.droppedOutbound.Add(1)
		return
	}
	select {
	case b.outboundCh <- frame:
	default:
		b.nat.droppedOutbound.Add(1)
	}
}

func (b *Bridge) drainOutbound() {
	for {
		select {
		case <-b.outboundCh:
			b.nat.droppedOutbound.Add(1)
		default:
			return
		}
	}
}

func (b *Bridge) acceptLoop() {
	defer b.wg.Done()
	for {
		conn, err := b.ln.Accept()
		if err != nil {
			return
		}
		b.serveConn(conn)
	}
}

func (b *Bridge) serveConn(conn net.Conn) {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		_ = conn.Close()
		return
	}
	prev := b.activeConn
	b.activeConn = conn
	b.mu.Unlock()
	if prev != nil {
		_ = prev.Close()
	}

	b.drainOutbound()
	b.hasActiveConn.Store(true)

	connCtx, connCancel := context.WithCancel(b.ctx)
	var connWG sync.WaitGroup
	connWG.Add(1)
	go func() {
		defer connWG.Done()
		b.writeLoop(connCtx, conn)
	}()

	b.readLoop(conn)
	b.hasActiveConn.Store(false)
	connCancel()
	_ = conn.Close()
	connWG.Wait()
	b.drainOutbound()

	b.mu.Lock()
	if b.activeConn == conn {
		b.activeConn = nil
	}
	b.mu.Unlock()
}

func (b *Bridge) readLoop(conn net.Conn) {
	br := bufio.NewReaderSize(conn, streamBufSize)
	var buf []byte
	for {
		frame, err := readFrame(br, buf)
		if err != nil {
			if !isClosedErr(err) {
				b.cfg.Logger("fastnat: read frame: %v", err)
			}
			return
		}
		buf = frame
		if reply := b.nat.injectGuestFrame(frame); reply != nil {
			b.enqueueOutbound(reply)
		}
	}
}

func (b *Bridge) writeLoop(ctx context.Context, conn net.Conn) {
	var scratch []byte
	for {
		select {
		case <-ctx.Done():
			return
		case frame := <-b.outboundCh:
			var err error
			scratch, err = writeFrame(conn, frame, scratch)
			if err != nil {
				if !isClosedErr(err) {
					b.cfg.Logger("fastnat: write frame: %v", err)
				}
				// Close conn so readLoop also exits cleanly instead of leaving a
				// half-open connection with no outbound writer.
				_ = conn.Close()
				return
			}
		}
	}
}

func prepareUnixSocketPath(path string) error {
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("fastnat: stat socket path %q: %w", path, err)
	}
	if fi.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("fastnat: refusing to overwrite non-socket path %q", path)
	}
	probe, dialErr := net.DialTimeout("unix", path, 200*time.Millisecond)
	if dialErr == nil {
		_ = probe.Close()
		return fmt.Errorf("fastnat: socket %q is already in use", path)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("fastnat: remove stale socket %q: %w", path, err)
	}
	return nil
}
