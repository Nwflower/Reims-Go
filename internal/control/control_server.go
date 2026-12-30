//go:build windows || unix

package control

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/control/vmtrace"
)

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
	onClose  func()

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

func startServer(listener net.Listener, handler Handler, options Options, hooks serverHooks, onClose func()) *Server {
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{
		listener: listener,
		handler:  handler,
		options:  options,
		cancel:   cancel,
		onClose:  onClose,
		gen:      options.InitialGeneration,
		conns:    make(map[net.Conn]*connState),
		sessions: make(map[string]*connState),
		hooks:    hooks,
	}
	s.acceptWG.Add(1)
	go s.acceptLoop(ctx)
	return s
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
		if s.onClose != nil {
			s.onClose()
		}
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
	var bound *Target
	cs.mu.Lock()
	if !cs.draining {
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	}
	cs.mu.Unlock()
	ready := func() {
		cs.mu.Lock()
		defer cs.mu.Unlock()
		if !cs.draining {
			_ = conn.SetReadDeadline(time.Time{})
		}
	}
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
		if h := req.Hello; h != nil {
			if bound != nil || len(targets) != 0 || req.CloseInput || len(req.RequestID) != 0 || len(req.Message) != 0 || req.PluginID == "" || req.Channel == "" || h.DataRoot == "" {
				_ = write(Response{Error: "invalid_connect_hello"})
				break
			}
			if cs.gen == 0 || h.Version != ConnectVersion || s.options.CheckRoot == nil {
				_ = write(Response{Error: ErrHostUpgrade.Error()})
				break
			}
			if err := s.options.CheckRoot(h.DataRoot, cs.gen); err != nil {
				_ = write(Response{Error: err.Error()})
				break
			}
			s.mu.Lock()
			current := !s.closing && !s.closed && s.gen == cs.gen
			s.mu.Unlock()
			if !current {
				_ = write(Response{Error: ErrHostNotReady.Error()})
				break
			}
			ready()
			bound = &Target{PluginID: req.PluginID, Channel: req.Channel}
			if write(Response{Ack: &ConnectAck{Version: ConnectVersion, ControlGen: cs.gen}}) != nil {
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
			if err := write(Response{RequestID: req.RequestID, Error: LegacyMissingMessage}); err != nil {
				break
			}
			continue
		}

		if bound == nil {
			if req.PluginID != HostPluginID || req.Channel != ChannelAutoInstall {
				_ = write(Response{RequestID: req.RequestID, Error: "connect_hello_required"})
				break
			}
			if len(targets) == 0 {
				ready()
			}
		}
		if bound != nil && (req.PluginID != bound.PluginID || req.Channel != bound.Channel) {
			_ = write(Response{RequestID: req.RequestID, Error: "connect_target_mismatch"})
			break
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
			result, err := s.dispatch(connCtx, req)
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

func (s *Server) dispatch(ctx context.Context, req Request) (result json.RawMessage, err error) {
	ctx, request := vmtrace.Begin(ctx, "control.dispatch", vmtrace.ControlDispatch)
	completed := false
	defer request.EndOnReturn(&completed, &err)
	result, err = s.handler(ctx, req.PluginID, req.Channel, req.Message)
	completed = true
	return result, err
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
// contexts, and closes every registered connection without waiting for stuck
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
