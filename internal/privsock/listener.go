package privsock

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"time"
)

var (
	// ErrNoListener reports a socket path nobody accepts connections on.
	ErrNoListener = errors.New("no process listens on the socket")
	// ErrUnmanaged reports an object the host must not treat as its socket: a
	// regular file, a directory, a link, a foreign owner or an unsafe parent.
	ErrUnmanaged = errors.New("not a socket the host manages")
	// ErrInUse reports a socket another process still listens on.
	ErrInUse = errors.New("the socket is still in use")
)

const probeTimeout = 2 * time.Second

// inspectSocket checks that path is a socket file of the current user inside a
// plain directory of the current user. A missing file reports ErrNoListener.
func inspectSocket(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return ErrNoListener
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("%w: %s is not a socket", ErrUnmanaged, path)
	}
	dir := filepath.Dir(path)
	parent, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !parent.IsDir() || parent.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return fmt.Errorf("%w: %s is not a plain directory", ErrUnmanaged, dir)
	}
	return checkOwner(dir, path)
}

// ListenerPID returns the process that listens on the socket at path. It
// connects, sends nothing and closes, so a listener must tolerate connections
// that carry no data.
func ListenerPID(path string) (int, error) {
	if err := inspectSocket(path); err != nil {
		return 0, err
	}
	conn, err := net.DialTimeout("unix", path, probeTimeout)
	if err != nil {
		if refused(err) {
			return 0, ErrNoListener
		}
		return 0, fmt.Errorf("probe socket %s: %w", path, err)
	}
	defer conn.Close()
	pid, err := peerPID(conn.(*net.UnixConn))
	if err != nil {
		return 0, fmt.Errorf("identify the listener of %s: %w", path, err)
	}
	return pid, nil
}

// RemoveStale deletes the socket file at path when nobody listens on it. A
// missing file is fine. Anything that is not the current user's socket stays.
func RemoveStale(path string) error {
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	pid, err := ListenerPID(path)
	if err == nil {
		return fmt.Errorf("%w: %s is served by process %d", ErrInUse, path, pid)
	}
	if !errors.Is(err, ErrNoListener) {
		return err
	}
	return removeSocket(path)
}
