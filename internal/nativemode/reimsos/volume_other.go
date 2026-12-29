//go:build !windows

package reimsos

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// ResolveVolumeGUID strictly resolves all symlinks on path (failing closed on
// broken or unreadable symlinks) and returns a stable device identifier.
func ResolveVolumeGUID(path string) (string, error) {
	cleaned := filepath.Clean(strings.TrimSpace(path))
	if cleaned == "" || cleaned == "." {
		return "", fmt.Errorf("empty path for volume lookup")
	}
	f, err := os.Open(cleaned)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return volumeFromHandle(f)
}

func volumeFromHandle(f *os.File) (string, error) {
	fi, err := f.Stat()
	if err != nil {
		return "", err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return "", fmt.Errorf("stat device ID unavailable for %s", f.Name())
	}
	return fmt.Sprintf("dev:%d", uint64(st.Dev)), nil
}

// SystemDriveVolumeGUID returns the root filesystem device identifier on Unix.
func SystemDriveVolumeGUID() (string, error) {
	return ResolveVolumeGUID("/")
}
