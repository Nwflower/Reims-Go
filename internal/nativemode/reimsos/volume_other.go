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
	realPath, err := filepath.EvalSymlinks(cleaned)
	if err != nil {
		return "", fmt.Errorf("resolve symlinks for %s: %w", cleaned, err)
	}
	fi, err := os.Stat(realPath)
	if err != nil {
		return "", err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return "", fmt.Errorf("stat device ID unavailable for %s", realPath)
	}
	return fmt.Sprintf("dev:%d", uint64(st.Dev)), nil
}

// SystemDriveVolumeGUID returns the root filesystem device identifier on Unix.
func SystemDriveVolumeGUID() (string, error) {
	return ResolveVolumeGUID("/")
}
