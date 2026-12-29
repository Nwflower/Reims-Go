//go:build !windows

package prociso

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/Nwflower/reims-go/internal/nativemode/journal"
)

const maxUnixIPCConns = 16

type unixServerConn struct {
	net.Conn
	slots   chan struct{}
	once    sync.Once
	replied bool
}

func (c *unixServerConn) Close() error {
	var err error
	c.once.Do(func() { err = c.Conn.Close(); <-c.slots })
	return err
}

// serveIPCConnection writes its first reply only after parsing auth (or
// immediately before returning on error). Preserve persistent RPC sessions.
func (c *unixServerConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if err == nil && !c.replied {
		c.replied = true
		err = c.SetReadDeadline(time.Time{})
	}
	return n, err
}

// LocalIPCServer listens on a mode-0600 owner-only AF_UNIX socket on Unix hosts.
type LocalIPCServer struct {
	sockPath string
	userSID  string
	tickets  *journal.TicketStore
	handler  IPCHandler
	ln       net.Listener
	tracker  *connTracker
}

// NewLocalIPCServer creates an owner-private Unix domain socket IPC server.
func NewLocalIPCServer(endpointName string, tickets *journal.TicketStore, handler IPCHandler, allowed ...journal.ProcessIdentity) (*LocalIPCServer, error) {
	return newUnixIPCServer(endpointName, tickets, handler, 5*time.Second, allowed...)
}
func newUnixIPCServer(endpointName string, tickets *journal.TicketStore, handler IPCHandler, authTimeout time.Duration, allowed ...journal.ProcessIdentity) (*LocalIPCServer, error) {
	sockPath := endpointName
	if !filepath.IsAbs(sockPath) {
		sockPath = filepath.Join(os.TempDir(), fmt.Sprintf("reims-nm-%d", os.Getuid()), endpointName+".sock")
	}
	if err := os.MkdirAll(filepath.Dir(sockPath), 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(filepath.Dir(sockPath), 0o700); err != nil {
		return nil, fmt.Errorf("chmod socket dir: %w", err)
	}
	if st, err := os.Lstat(sockPath); err == nil {
		if st.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("refusing to overwrite non-socket path %s", sockPath)
		}
		// Only unlink when Dial definitively proves a stale endpoint (ECONNREFUSED).
		// Active sockets (dErr == nil) or ambiguous errors (timeout, EACCES) fail closed.
		probe, dErr := net.DialTimeout("unix", sockPath, 100*time.Millisecond)
		if dErr == nil {
			_ = probe.Close()
			return nil, fmt.Errorf("IPC socket %s is already active", sockPath)
		}
		if !errors.Is(dErr, syscall.ECONNREFUSED) {
			return nil, fmt.Errorf("cannot verify stale socket %s: %w", sockPath, dErr)
		}
		if err := os.Remove(sockPath); err != nil {
			return nil, err
		}
	}
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(sockPath, 0o600); err != nil {
		// net.UnixListener unlinks the exact socket it created on Close().
		_ = ln.Close()
		return nil, fmt.Errorf("chmod socket %s: %w", sockPath, err)
	}
	srv := &LocalIPCServer{
		sockPath: sockPath,
		userSID:  journal.CurrentUserSID(),
		tickets:  tickets,
		handler:  handler,
		ln:       ln,
		tracker:  newConnTracker(allowed),
	}
	srv.tracker.wg.Add(1)
	go srv.acceptLoop(authTimeout)
	return srv, nil
}

// Endpoint returns the Unix socket path.
func (s *LocalIPCServer) Endpoint() string { return s.sockPath }

func (s *LocalIPCServer) acceptLoop(authTimeout time.Duration) {
	slots := make(chan struct{}, maxUnixIPCConns)
	defer s.tracker.wg.Done()
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		peer, err := unixPeerIdentity(conn)
		if err != nil {
			_ = conn.Close()
			continue
		}
		select {
		case slots <- struct{}{}:
		default:
			_ = conn.Close()
			continue
		}
		client := &unixServerConn{Conn: conn, slots: slots}
		if err := client.SetReadDeadline(time.Now().Add(authTimeout)); err != nil {
			_ = client.Close()
			continue
		}
		if !s.tracker.serve(client, peer, s.userSID, s.tickets, s.handler) {
			return
		}
	}
}

// Close stops accepting, actively closes all connected clients so blocked reads
// unblock immediately, waits for handler goroutines, and removes the socket.
func (s *LocalIPCServer) Close() {
	if s == nil {
		return
	}
	already, active := s.tracker.beginClose()
	if already {
		return
	}
	// net.UnixListener unlinks the exact socket it bound on Close(); never
	// os.Remove after wg.Wait() when a newer listener could own sockPath.
	_ = s.ln.Close()
	for _, c := range active {
		_ = c.Close()
	}
	s.tracker.wg.Wait()
}

func dialLocalIPC(ctx context.Context, endpointName, ticket string, expected *journal.ProcessIdentity) (*LocalIPCClient, error) {
	sockPath := endpointName
	if !filepath.IsAbs(sockPath) {
		sockPath = filepath.Join(os.TempDir(), fmt.Sprintf("reims-nm-%d", os.Getuid()), endpointName+".sock")
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", sockPath)
	if err != nil {
		return nil, err
	}
	if expected != nil {
		peer, err := unixPeerIdentity(conn)
		if err != nil || peer.UserSID != journal.CurrentUserSID() || !MatchesProcess(peer.PID, *expected) {
			_ = conn.Close()
			return nil, ErrIPCUnauthorized
		}
	}
	return newAuthenticatedIPCClient(ctx, conn, ticket)
}
