//go:build windows

package control

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"time"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

func currentUserScope() string {
	token := windows.GetCurrentProcessToken()
	user, err := token.GetTokenUser()
	if err != nil {
		return "unknown"
	}
	sum := sha256.Sum256([]byte(user.User.Sid.String()))
	return hex.EncodeToString(sum[:8])
}

type connState struct {
	conn     net.Conn
	session  string
	gen      uint64
	mu       sync.Mutex
	active   int
	draining bool
}

type serverHooks struct {
	afterAccept       func()
	afterRegister     func(session string)
	beforeServeConn   func(session string)
	afterScan         func()
	afterDrainClosing func()
	afterDrainSweep   func()
}

type Server struct {
	listener net.Listener
	handler  Handler
	options  Options
	cancel   context.CancelFunc

	// mu is a strict leaf lock (aside from connState.mu): never invoke user
	// callbacks while holding mu so callers such as App may safely synchronize
	// host generations under App.mu -> Server.mu.
	mu          sync.Mutex
	gen         uint64
	closing     bool
	closed      bool
	conns       map[net.Conn]*connState
	sessions    map[string]*connState
	acceptWG    sync.WaitGroup
	connWG      sync.WaitGroup
	listenerEnd sync.Once
	listenerErr error
	transportOp sync.Once
	hooks       serverHooks
}

func ListenWithOptions(pipeName string, handler Handler, options Options) (*Server, error) {
	return listenWithHooks(pipeName, handler, options, serverHooks{})
}

func listenWithHooks(pipeName string, handler Handler, options Options, hooks serverHooks) (*Server, error) {
	if handler == nil {
		return nil, errors.New("control handler is required")
	}
	token := windows.GetCurrentProcessToken()
	user, err := token.GetTokenUser()
	if err != nil {
		return nil, fmt.Errorf("read current user SID: %w", err)
	}
	descriptor := "D:P(A;;GA;;;" + user.User.Sid.String() + ")"
	listener, err := winio.ListenPipe(pipeName, &winio.PipeConfig{
		SecurityDescriptor: descriptor,
		InputBufferSize:    64 * 1024,
		OutputBufferSize:   64 * 1024,
	})
	if err != nil {
		return nil, fmt.Errorf("listen on the Reims-Go control pipe: %w", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{
		listener: listener,
		handler:  handler,
		options:  options,
		cancel:   cancel,
		gen:      options.InitialGeneration,
		conns:    make(map[net.Conn]*connState),
		sessions: make(map[string]*connState),
		hooks:    hooks,
	}
	s.acceptWG.Add(1)
	go s.acceptLoop(ctx)
	return s, nil
}

func Dial(ctx context.Context) (net.Conn, error) {
	return winio.DialPipeContext(ctx, PipeName())
}

// SetGeneration updates the active host generation atomically with accept
// registration. Connections accepted before SetGeneration keep their original
// generation even if serveConn has not been scheduled yet.
func (s *Server) SetGeneration(gen uint64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.gen = gen
	s.mu.Unlock()
}

// SessionGeneration returns the host generation stamped on session when it was
// registered in acceptLoop.
func (s *Server) SessionGeneration(session string) (uint64, bool) {
	if s == nil || session == "" {
		return 0, false
	}
	s.mu.Lock()
	cs, ok := s.sessions[session]
	var gen uint64
	if ok {
		gen = cs.gen
	}
	s.mu.Unlock()
	return gen, ok
}

func (s *Server) closeListener() error {
	s.listenerEnd.Do(func() {
		s.listenerErr = s.listener.Close()
	})
	return s.listenerErr
}

func (s *Server) acceptLoop(ctx context.Context) {
	defer s.acceptWG.Done()
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}
		if s.hooks.afterAccept != nil {
			s.hooks.afterAccept()
		}
		session := newSessionID()
		s.mu.Lock()
		if s.closing || s.closed {
			s.mu.Unlock()
			_ = conn.Close()
			continue
		}
		// Stamp cs.gen atomically inside the same s.mu critical section as
		// registering s.conns[conn] so SetGeneration can never race between
		// connection registration and generation binding.
		cs := &connState{conn: conn, session: session, gen: s.gen}
		s.conns[conn] = cs
		if session != "" {
			s.sessions[session] = cs
		}
		s.connWG.Add(1)
		s.mu.Unlock()
		if s.hooks.afterRegister != nil {
			s.hooks.afterRegister(session)
		}
		if s.options.OnSessionStart != nil && session != "" {
			s.options.OnSessionStart(session)
		}
		go s.serveConn(ctx, cs, session)
	}
}

func (s *Server) serveConn(serverCtx context.Context, cs *connState, session string) {
	conn := cs.conn
	defer s.connWG.Done()
	defer func() {
		s.mu.Lock()
		delete(s.conns, conn)
		if session != "" {
			delete(s.sessions, session)
		}
		s.mu.Unlock()
		_ = conn.Close()
	}()
	defer func() {
		if s.options.OnSessionClose != nil && session != "" {
			s.options.OnSessionClose(session)
		}
	}()
	if s.hooks.beforeServeConn != nil {
		s.hooks.beforeServeConn(session)
	}
	connCtx, cancel := context.WithCancel(WithSessionGen(WithSession(serverCtx, session), cs.gen))
	defer cancel()
	// Only the read loop below writes targets; the deferred report runs after
	// every handler has returned and before OnSessionClose.
	targets := make(map[Target]struct{})
	defer func() {
		if s.options.OnSessionEnd == nil || session == "" || len(targets) == 0 {
			return
		}
		s.mu.Lock()
		staleGen := cs.gen != s.gen
		s.mu.Unlock()
		if staleGen {
			return
		}
		list := make([]Target, 0, len(targets))
		for target := range targets {
			list = append(list, target)
		}
		s.options.OnSessionEnd(session, list)
	}()
	var handlers sync.WaitGroup
	var writeMu sync.Mutex
	writer := bufio.NewWriter(conn)
	write := func(response Response) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return writeResponse(writer, response)
	}

	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 64*1024), MaxFrameBytes)
	inputClosed := false
	hostStoppedRead := false
	for scanner.Scan() {
		if s.hooks.afterScan != nil {
			s.hooks.afterScan()
		}
		var req Request
		if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
			if writeErr := write(Response{Error: "invalid control request"}); writeErr != nil {
				break
			}
			continue
		}
		if req.CloseInput {
			if req.PluginID != "" || req.Channel != "" || len(req.Message) != 0 {
				if err := write(Response{RequestID: req.RequestID, Error: "close-input control request must not include a plugin message"}); err != nil {
					break
				}
				continue
			}
			inputClosed = true
			break
		}
		if req.PluginID == "" || req.Channel == "" || len(req.Message) == 0 || !json.Valid(req.Message) {
			if err := write(Response{RequestID: req.RequestID, Error: "plugin, channel and valid JSON message are required"}); err != nil {
				break
			}
			continue
		}

		// Atomically check closing/generation state and admit the handler so
		// Drain/Close and SetGeneration can never miss an in-flight call or
		// admit calls on stale generations.
		s.mu.Lock()
		shuttingDown := s.closing || s.closed
		staleGen := cs.gen != s.gen
		if !shuttingDown && !staleGen {
			cs.mu.Lock()
			cs.active++
			cs.mu.Unlock()
		}
		s.mu.Unlock()
		if shuttingDown {
			hostStoppedRead = true
			_ = write(Response{RequestID: req.RequestID, Error: ErrHostShuttingDown.Error()})
			break
		}
		if staleGen {
			if err := write(Response{RequestID: req.RequestID, Error: ErrHostNotReady.Error()}); err != nil {
				break
			}
			continue
		}

		targets[Target{PluginID: req.PluginID, Channel: req.Channel}] = struct{}{}
		handlers.Add(1)
		go func(req Request) {
			defer func() {
				cs.mu.Lock()
				cs.active--
				cs.mu.Unlock()
				handlers.Done()
			}()
			result, err := s.handler(connCtx, req.PluginID, req.Channel, req.Message)
			response := Response{RequestID: req.RequestID, Message: result}
			if err != nil {
				response = Response{RequestID: req.RequestID, Error: err.Error()}
			}
			if err := write(response); err != nil {
				cancel()
			}
		}(req)
	}
	cs.mu.Lock()
	draining := cs.draining
	cs.mu.Unlock()
	if !inputClosed && !hostStoppedRead && !(draining && isReadTimeout(scanner.Err())) {
		// EOF or a read failure without an explicit drain frame (other than a
		// host-initiated Drain read stop) means the client abandoned the
		// session. Cancel its outstanding channel calls.
		cancel()
	}
	handlers.Wait()
}

func isReadTimeout(err error) bool {
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func writeResponse(writer *bufio.Writer, response Response) error {
	frame, err := json.Marshal(response)
	if err != nil {
		return err
	}
	if len(frame) > MaxFrameBytes {
		return errors.New("control response exceeds frame limit")
	}
	if _, err := writer.Write(frame); err != nil {
		return err
	}
	if err := writer.WriteByte('\n'); err != nil {
		return err
	}
	return writer.Flush()
}

// forceCloseTransport stops accepting connections, cancels all handler
// contexts, and closes every registered pipe without waiting for stuck
// handlers that ignore context cancellation.
func (s *Server) forceCloseTransport() {
	s.transportOp.Do(func() {
		s.mu.Lock()
		s.closing = true
		s.closed = true
		s.mu.Unlock()

		s.cancel()
		_ = s.closeListener()
		// Wait for acceptLoop to finish so s.conns is frozen and no new
		// connWG.Add can race with connWG.Wait.
		s.acceptWG.Wait()

		s.mu.Lock()
		conns := make([]net.Conn, 0, len(s.conns))
		for conn := range s.conns {
			conns = append(conns, conn)
		}
		s.mu.Unlock()
		for _, conn := range conns {
			_ = conn.Close()
		}
	})
}

// Drain stops accepting new connections and new requests on existing
// connections, immediately wakes all connection read loops, and waits for
// already-accepted handlers to finish until ctx expires.
//
// Client contract once Drain begins:
//   - Any request already read by the server's read loop (whether the
//     connection has active handlers or was previously idle) receives an
//     explicit ErrHostShuttingDown error response because Drain wakes read loops
//     via SetReadDeadline without prematurely tearing down the write half.
//   - Truly idle connections wake immediately from Read with a timeout and
//     close cleanly without waiting for the client to disconnect.
//   - Unread follow-up requests sent after the read loop exits observe pipe
//     closure/EOF while already-accepted handlers flush their responses.
//   - If ctx expires before all handlers finish, Drain force-closes the
//     transport (canceling handler contexts and closing all pipes) and returns
//     ctx.Err() promptly without blocking indefinitely on a handler that
//     ignores cancellation.
func (s *Server) Drain(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	s.closing = true
	s.mu.Unlock()

	if s.hooks.afterDrainClosing != nil {
		s.hooks.afterDrainClosing()
	}

	listenerErr := s.closeListener()
	// Wait for acceptLoop to stop before inspecting conns so no newly accepted
	// connection can slip past the drain sweep.
	s.acceptWG.Wait()

	s.mu.Lock()
	conns := make([]*connState, 0, len(s.conns))
	for _, cs := range s.conns {
		conns = append(conns, cs)
	}
	s.mu.Unlock()

	now := time.Now()
	for _, cs := range conns {
		cs.mu.Lock()
		cs.draining = true
		cs.mu.Unlock()
		// Wake every read loop via read deadline without breaking the write
		// half: idle connections exit Read immediately and close, while any
		// already-read request (even with active==0) can still flush its
		// ErrHostShuttingDown frame and active handlers can flush responses.
		_ = cs.conn.SetReadDeadline(now)
	}
	if s.hooks.afterDrainSweep != nil {
		s.hooks.afterDrainSweep()
	}

	done := make(chan struct{})
	go func() {
		s.connWG.Wait()
		close(done)
	}()

	select {
	case <-done:
		s.forceCloseTransport()
		return listenerErr
	case <-ctx.Done():
		s.forceCloseTransport()
		return ctx.Err()
	}
}

// Close force-closes the transport and waits for all connection goroutines and
// OnSessionEnd/OnSessionClose callbacks to exit.
func (s *Server) Close() error {
	if s == nil {
		return nil
	}
	s.forceCloseTransport()
	s.connWG.Wait()
	return s.listenerErr
}
