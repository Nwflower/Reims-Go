//go:build unix

package coreipc

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"syscall"
)

type socketListener struct {
	*net.UnixListener
	dir string
}

func (l *socketListener) Close() error {
	err := l.UnixListener.Close()
	if err == nil {
		err = os.Remove(l.dir)
	}
	return err
}

func listenLocal() (net.Listener, error) {
	// Keep paths within sockaddr_un, even when macOS TMPDIR is long.
	dir, err := os.MkdirTemp("/tmp", "reims-core-")
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "ipc")
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		os.Remove(dir)
		return nil, err
	}
	s := &socketListener{l, dir}
	if err = os.Chmod(path, 0600); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func dialLocal(ctx context.Context, path string) (net.Conn, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, ErrAuth
	}
	for p, want := range map[string]os.FileMode{filepath.Dir(path): os.ModeDir | 0700, path: os.ModeSocket | 0600} {
		info, err := os.Lstat(p)
		if err != nil {
			return nil, err
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || int(st.Uid) != os.Getuid() || info.Mode() != want {
			return nil, ErrAuth
		}
	}
	return (&net.Dialer{}).DialContext(ctx, "unix", path)
}

func identify(raw net.Conn, _ bool) (Peer, error) {
	sc, err := raw.(*net.UnixConn).SyscallConn()
	if err != nil {
		return Peer{}, err
	}
	var pid, uid int
	var credErr error
	err = sc.Control(func(fd uintptr) { pid, uid, credErr = socketCredentials(int(fd)) })
	if err != nil || credErr != nil || uid != os.Getuid() {
		return Peer{}, ErrAuth
	}
	return Peer{PID: pid}, nil
}
