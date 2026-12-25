//go:build unix

package rootfs

import (
	"fmt"
	"os"
	"syscall"
)

// SharedDirectoryID returns an OS-specific directory identity token so a
// replaced directory at the same path invalidates prior sync state.
func SharedDirectoryID(dir *os.File) (string, error) {
	info, err := dir.Stat()
	if err != nil {
		return "", err
	}
	stat := info.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%x:%x", stat.Dev, stat.Ino), nil
}
