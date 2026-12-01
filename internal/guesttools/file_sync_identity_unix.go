//go:build unix

package guesttools

import (
	"fmt"
	"os"
	"syscall"
)

func sharedDirectoryID(dir *os.File) (string, error) {
	info, err := dir.Stat()
	if err != nil {
		return "", err
	}
	stat := info.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%x:%x", stat.Dev, stat.Ino), nil
}
