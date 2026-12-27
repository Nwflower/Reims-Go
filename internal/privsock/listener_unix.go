//go:build unix

package privsock

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"syscall"
)

func refused(err error) bool { return errors.Is(err, syscall.ECONNREFUSED) }

func peerPID(conn *net.UnixConn) (int, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, err
	}
	var pid int
	var optErr error
	if err := raw.Control(func(fd uintptr) { pid, optErr = socketPeerPID(int(fd)) }); err != nil {
		return 0, err
	}
	return pid, optErr
}

// checkOwner requires a private directory and a socket of the current user.
func checkOwner(dir, path string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if err := checkPrivateDirInfo(dir, info); err != nil {
		return fmt.Errorf("%w: %w", ErrUnmanaged, err)
	}
	entry, err := os.Lstat(path)
	if err != nil {
		return err
	}
	st, ok := entry.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%w: %s is not owned by the current user", ErrUnmanaged, path)
	}
	return nil
}

// removeSocket unlinks an inspected socket. Its directory is writable only by
// the current user, and unlink never follows a link.
func removeSocket(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove socket %s: %w", path, err)
	}
	return nil
}
