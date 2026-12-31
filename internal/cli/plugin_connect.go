package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/control"
	"github.com/Nwflower/reims-go/internal/dataroot"
)

func pluginConnect(args []string, dataRoot string) error {
	if len(args) != 2 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
		return errors.New("usage: reims-go plugin connect <plugin-id> <channel>")
	}
	pluginID, channel := strings.TrimSpace(args[0]), strings.TrimSpace(args[1])
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	root, err := filepath.Abs(strings.TrimSpace(dataRoot))
	if err != nil || strings.TrimSpace(dataRoot) == "" {
		return control.ErrDataRootMismatch
	}
	// cmdPlugin passes the resolved config. Treat every override of the
	// location pointer as explicit, including programmatic CLI invocations.
	explicit := !dataroot.SamePath(root, config.CurrentDataRoot())
	for _, arg := range os.Args[1:] {
		if arg == "plugin" {
			break
		}
		flag, _, _ := strings.Cut(arg, "=")
		if flag == "--data-root" || flag == "-data-root" {
			explicit = true
			break
		}
	}
	hello := control.ConnectHello{Version: control.ConnectVersion, DataRoot: root, Explicit: explicit}
	conn, err := dialPluginControl(ctx, root)
	if err != nil {
		return err
	}
	reader, err := verifyPluginHost(ctx, conn, hello, pluginID, channel)
	if err != nil {
		_ = conn.Close()
		return err
	}
	return runPluginConnect(ctx, conn, reader, os.Stdin, os.Stdout, os.Stderr, pluginID, channel)
}

// Verify the same connection that will carry stdin. Never retry a failed
// handshake on another endpoint, and never consume stdin before acceptance.
func verifyPluginHost(ctx context.Context, conn net.Conn, hello control.ConnectHello, pluginID, channel string) (*bufio.Reader, error) {
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return nil, err
	}
	defer conn.SetDeadline(time.Time{})
	req := control.Request{Hello: &hello, PluginID: pluginID, Channel: channel}
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return nil, err
	}
	reader := bufio.NewReader(conn)
	line, err := reader.ReadString('\n')
	if err != nil && (err != io.EOF || len(line) == 0) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, control.ErrHostUpgrade
	}
	var reply control.Response
	decoder := json.NewDecoder(strings.NewReader(strings.TrimRight(line, "\r\n")))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&reply) != nil || decoder.Decode(new(any)) != io.EOF || len(reply.Message) != 0 || len(reply.RequestID) != 0 || reply.Ack != nil && reply.Error != "" {
		return nil, control.ErrHostUpgrade
	}
	switch reply.Error {
	case control.LegacyMissingMessage:
		if !hello.Explicit && dataroot.SamePath(hello.DataRoot, config.CurrentDataRoot()) {
			return reader, nil
		}
		return nil, control.ErrHostUpgrade
	case control.ErrDataRootMismatch.Error():
		return nil, control.ErrDataRootMismatch
	case control.ErrHostUpgrade.Error():
		return nil, control.ErrHostUpgrade
	case "":
		if reply.Ack == nil || reply.Ack.ControlGen == 0 || reply.Ack.Version != control.ConnectVersion {
			return nil, control.ErrHostUpgrade
		}
		return reader, nil
	default:
		return nil, errors.New(reply.Error)
	}
}

func runPluginConnect(ctx context.Context, conn net.Conn, connReader io.Reader, input io.Reader, output, errorOutput io.Writer, pluginID, channel string) error {
	finished := make(chan struct{})
	defer close(finished)
	defer conn.Close()
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-finished:
		}
	}()

	encoder := json.NewEncoder(conn)
	stdinDone := make(chan error, 1)
	go func() {
		scanner := bufio.NewScanner(input)
		scanner.Buffer(make([]byte, 64*1024), control.MaxFrameBytes)
		for scanner.Scan() {
			message := append(json.RawMessage(nil), scanner.Bytes()...)
			if !json.Valid(message) {
				stdinDone <- errors.New("MCP input line is not valid JSON")
				_ = conn.Close()
				return
			}
			var rpcRequest struct {
				ID json.RawMessage `json:"id"`
			}
			_ = json.Unmarshal(message, &rpcRequest)
			if err := encoder.Encode(control.Request{PluginID: pluginID, Channel: channel, Message: message, RequestID: rpcRequest.ID}); err != nil {
				stdinDone <- err
				_ = conn.Close()
				return
			}
		}
		if err := scanner.Err(); err != nil {
			stdinDone <- err
			_ = conn.Close()
			return
		}
		if err := encoder.Encode(control.Request{CloseInput: true}); err != nil {
			stdinDone <- err
			_ = conn.Close()
			return
		}
		stdinDone <- nil
	}()

	responseScanner := bufio.NewScanner(connReader)
	responseScanner.Buffer(make([]byte, 64*1024), control.MaxFrameBytes)
	for responseScanner.Scan() {
		var response control.Response
		if err := json.Unmarshal(responseScanner.Bytes(), &response); err != nil {
			return fmt.Errorf("decode host control response: %w", err)
		}
		if response.Error != "" {
			if len(response.RequestID) == 0 {
				if _, err := fmt.Fprintln(errorOutput, "plugin connect: "+response.Error); err != nil {
					return err
				}
				continue
			}
			frame, err := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      response.RequestID,
				"error": map[string]any{
					"code":    -32000,
					"message": response.Error,
				},
			})
			if err != nil {
				return err
			}
			if _, err := output.Write(append(frame, '\n')); err != nil {
				return err
			}
			continue
		}
		if len(response.Message) > 0 && string(response.Message) != "null" {
			if _, err := output.Write(response.Message); err != nil {
				return err
			}
			if _, err := output.Write([]byte{'\n'}); err != nil {
				return err
			}
		}
	}
	if err := responseScanner.Err(); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	select {
	case stdinErr := <-stdinDone:
		if stdinErr != nil && ctx.Err() == nil {
			return stdinErr
		}
	default:
	}
	if ctx.Err() != nil {
		return nil
	}
	return nil
}

func waitForPluginControl(ctx context.Context) (net.Conn, error) {
	deadline := time.NewTimer(15 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	var lastErr error
	for {
		conn, err := control.Dial(ctx)
		if err == nil {
			return conn, nil
		}
		lastErr = err
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline.C:
			return nil, lastErr
		case <-ticker.C:
		}
	}
}
