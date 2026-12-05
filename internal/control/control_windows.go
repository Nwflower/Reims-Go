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
	"sync"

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

type Server struct {
	listener net.Listener
	handler  Handler
	options  Options
	cancel   context.CancelFunc

	mu    sync.Mutex
	conns map[net.Conn]struct{}
	wg    sync.WaitGroup
}

func ListenWithOptions(pipeName string, handler Handler, options Options) (*Server, error) {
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
	s := &Server{listener: listener, handler: handler, options: options, cancel: cancel, conns: make(map[net.Conn]struct{})}
	s.wg.Add(1)
	go s.acceptLoop(ctx)
	return s, nil
}

func Dial(ctx context.Context) (net.Conn, error) {
	return winio.DialPipeContext(ctx, PipeName())
}

func (s *Server) acceptLoop(ctx context.Context) {
	defer s.wg.Done()
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			select {
			case <-ctx.Done():
				return
			default:
			}
			return
		}
		s.mu.Lock()
		s.conns[conn] = struct{}{}
		s.wg.Add(1)
		s.mu.Unlock()
		go s.serveConn(ctx, conn)
	}
}

func (s *Server) serveConn(serverCtx context.Context, conn net.Conn) {
	defer s.wg.Done()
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
		targets[Target{PluginID: req.PluginID, Channel: req.Channel}] = struct{}{}
		handlers.Add(1)
		go func(req Request) {
			defer handlers.Done()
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
	if !inputClosed {
		// EOF or a read failure without an explicit drain frame means the
		// client abandoned the session. Cancel its outstanding channel calls.
		cancel()
	}
	handlers.Wait()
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

func (s *Server) Close() error {
	if s == nil {
		return nil
	}
	s.cancel()
	listenerErr := s.listener.Close()
	s.mu.Lock()
	for conn := range s.conns {
		_ = conn.Close()
	}
	s.mu.Unlock()
	s.wg.Wait()
	return listenerErr
}
