//go:build unix

package host

import (
	"errors"
	"os"
	"syscall"
)

func chainFileVersion(path string) (chainVersion, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return chainVersion{}, errors.Is(err, os.ErrNotExist)
	}
	version := chainVersion{exists: true, size: info.Size(), modified: info.ModTime(), mode: uint32(info.Mode())}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return version, false
	}
	version.id = chainFileID{volume: uint64(stat.Dev), index: uint64(stat.Ino)}
	return version, true
}
