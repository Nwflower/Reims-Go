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
	mu       sync.Mutex
	active   int
	draining bool
}

type Server struct {
	listener net.Listener
	handler  Handler
	options  Options
	cancel   context.CancelFunc

	mu          sync.Mutex
	closing     bool
	closed      bool
	conns       map[net.Conn]*connState
	acceptWG    sync.WaitGroup
	connWG      sync.WaitGroup
	listenerEnd sync.Once
	listenerErr error
	closeOnce   sync.Once
	afterAccept func() // unexported test seam for Accept-vs-Close races
}

func ListenWithOptions(pipeName string, handler Handler, options Options) (*Server, error) {
	return listenWithOptions(pipeName, handler, options, nil)
}

func listenWithOptions(pipeName string, handler Handler, options Options, afterAccept func()) (*Server, error) {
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
		listener:    listener,
		handler:     handler,
		options:     options,
		cancel:      cancel,
		conns:       make(map[net.Conn]*connState),
		afterAccept: afterAccept,
	}
	s.acceptWG.Add(1)
	go s.acceptLoop(ctx)
	return s, nil
}

func Dial(ctx context.Context) (net.Conn, error) {
	return winio.DialPipeContext(ctx, PipeName())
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
		if hook := s.afterAccept; hook != nil {
			hook()
		}
		s.mu.Lock()
		if s.closing || s.closed {
			s.mu.Unlock()
			_ = conn.Close()
			continue
		}
		cs := &connState{conn: conn}
		s.conns[conn] = cs
		s.connWG.Add(1)
		s.mu.Unlock()
		go s.serveConn(ctx, cs)
	}
}

func (s *Server) serveConn(serverCtx context.Context, cs *connState) {
	conn := cs.conn
	defer s.connWG.Done()
	defer func() {
		s.mu.Lock()
		delete(s.conns, conn)
		s.mu.Unlock()
		_ = conn.Close()
	}()

	session := newSessionID()
	connCtx, cancel := context.WithCancel(WithSession(serverCtx, session))
	defer cancel()
	// Only the read loop below writes targets; the deferred report runs after
	// every handler has returned.
	targets := make(map[Target]struct{})
	defer func() {
		if s.options.OnSessionEnd == nil || session == "" || len(targets) == 0 {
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

		// Atomically check closing state and admit the handler so Drain/Close
		// can never miss an in-flight call or admit new calls after stopping intake.
		s.mu.Lock()
		reject := s.closing || s.closed
		if !reject {
			cs.mu.Lock()
			cs.active++
			cs.mu.Unlock()
		}
		s.mu.Unlock()
		if reject {
			hostStoppedRead = true
			_ = write(Response{RequestID: req.RequestID, Error: ErrHostShuttingDown.Error()})
			break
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

// Drain stops accepting new connections and new requests on existing
// connections, immediately wakes idle connection read loops, and waits for
// already-accepted handlers to finish until ctx expires. If ctx expires before
// handlers finish, Drain escalates to a hard Close and returns ctx.Err().
func (s *Server) Drain(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	s.closing = true
	s.mu.Unlock()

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
		active := cs.active
		cs.mu.Unlock()
		if active == 0 {
			// Idle connections never block drain.
			_ = cs.conn.Close()
		} else {
			// Wake the read loop without breaking the write half so accepted
			// handlers can still flush their final response.
			_ = cs.conn.SetReadDeadline(now)
		}
	}

	done := make(chan struct{})
	go func() {
		s.connWG.Wait()
		close(done)
	}()

	select {
	case <-done:
		_ = s.Close()
		return listenerErr
	case <-ctx.Done():
		_ = s.Close()
		<-done
		return ctx.Err()
	}
}

func (s *Server) Close() error {
	if s == nil {
		return nil
	}
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closing = true
		s.closed = true
		s.mu.Unlock()

		s.cancel()
		_ = s.closeListener()
		// Wait for acceptLoop to finish so s.conns is frozen and no new
		// connWG.Add can race with connWG.Wait below.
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
		s.connWG.Wait()
	})
	return s.listenerErr
}
