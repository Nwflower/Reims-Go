//go:build unix

package linuxhost

import (
	"os"
	"syscall"
)

func scopeIdentity(dir *os.Root) (uint64, uint64, error) {
	info, err := dir.Stat(".")
	if err != nil {
		return 0, 0, err
	}
	stat := info.Sys().(*syscall.Stat_t)
	return uint64(stat.Dev), uint64(stat.Ino), nil
}
