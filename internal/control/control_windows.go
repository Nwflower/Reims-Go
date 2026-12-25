//go:build windows

package control

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"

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
	return startServer(listener, handler, options, hooks, nil), nil
}

func Dial(ctx context.Context) (net.Conn, error) {
	return winio.DialPipeContext(ctx, PipeName())
}
