//go:build unix

package control

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"syscall"
	"time"

	"github.com/Nwflower/reims-go/internal/privsock"
)

func currentUserScope() string {
	sum := sha256.Sum256([]byte("uid:" + strconv.Itoa(os.Getuid())))
	return hex.EncodeToString(sum[:8])
}

func ListenWithOptions(socketPath string, handler Handler, options Options) (*Server, error) {
	return listenWithHooks(socketPath, handler, options, serverHooks{})
}

func listenWithHooks(socketPath string, handler Handler, options Options, hooks serverHooks) (*Server, error) {
	if handler == nil {
		return nil, errors.New("control handler is required")
	}
	if socketPath == "" {
		socketPath = PipeName()
	}
	listener, err := listenUnix(socketPath)
	if err != nil {
		return nil, err
	}
	return startServer(listener, handler, options, hooks, func() { _ = os.Remove(socketPath) }), nil
}

func listenUnix(socketPath string) (net.Listener, error) {
	if err := privsock.Prepare(socketPath); err != nil {
		return nil, fmt.Errorf("prepare the Reims-Go control socket directory: %w", err)
	}
	if info, err := os.Lstat(socketPath); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("Reims-Go control socket path is a symlink")
	}
	ln, err := net.Listen("unix", socketPath)
	if err != nil && errors.Is(err, syscall.EADDRINUSE) {
		if conn, dialErr := net.DialTimeout("unix", socketPath, 200*time.Millisecond); dialErr == nil {
			_ = conn.Close()
			return nil, fmt.Errorf("listen on the Reims-Go control socket: %w", err)
		}
		if info, statErr := os.Lstat(socketPath); statErr == nil && info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("Reims-Go control socket path is a symlink")
		}
		_ = os.Remove(socketPath)
		ln, err = net.Listen("unix", socketPath)
	}
	if err != nil {
		return nil, fmt.Errorf("listen on the Reims-Go control socket: %w", err)
	}
	if err := os.Chmod(socketPath, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(socketPath)
		return nil, fmt.Errorf("restrict the Reims-Go control socket: %w", err)
	}
	return &unixListener{Listener: ln, uid: uint32(os.Getuid())}, nil
}

type unixListener struct {
	net.Listener
	uid uint32
}

func (l *unixListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if unixPeerUID(conn) == l.uid {
			return conn, nil
		}
		_ = conn.Close()
	}
}

func Dial(ctx context.Context) (net.Conn, error) {
	primary := PipeName()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", primary)
	if err == nil || (!errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOENT)) {
		return conn, err
	}
	// Desktop and CLI sessions can differ in XDG_RUNTIME_DIR (e.g. graphical
	// session vs SSH/cron/sudo). Retry other private candidate directories when
	// the primary socket path does not exist.
	exe, exeErr := os.Executable()
	if exeErr != nil {
		exe = "reims-go"
	}
	exeHash, userScope := executableScope(exe)
	for _, cand := range privsock.ControlSocketCandidates(exeHash, userScope) {
		if cand == "" || cand == primary {
			continue
		}
		if _, statErr := os.Stat(cand); statErr != nil {
			continue
		}
		if altConn, altErr := d.DialContext(ctx, "unix", cand); altErr == nil {
			return altConn, nil
		}
	}
	return nil, fmt.Errorf("%w (if Reims-Go desktop is running in another session, check XDG_RUNTIME_DIR)", err)
}
