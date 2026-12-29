package dataroot

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Nwflower/reims-go/internal/config"
)

// CheckDesktopRoot protects VM handoffs against same-named VMs in a
// different library. An implicit target follows the local location pointer.
func CheckDesktopRoot(active, requested string) error {
	if requested == "" {
		cfg, err := config.Load("")
		if err != nil {
			return err
		}
		requested = cfg.DataRoot
	}
	if !SamePath(active, requested) {
		return errors.New("desktop is using another data folder")
	}
	return nil
}

// SamePath reports whether a and b refer to the same directory or file path.
// It normalizes whitespace, relative segments, and Windows case differences,
// and falls back to os.SameFile so junctions, symlinks, and short-path aliases
// resolve to the same identity.
func SamePath(a, b string) bool {
	a = strings.TrimSpace(a)
	b = strings.TrimSpace(b)
	if a == "" || b == "" {
		return false
	}
	aa := cleanAbsPath(a)
	bb := cleanAbsPath(b)
	if runtime.GOOS == "windows" {
		if strings.EqualFold(aa, bb) {
			return true
		}
	} else if aa == bb {
		return true
	}
	if rel, err := filepath.Rel(aa, bb); err == nil && rel == "." {
		return true
	}
	left, errA := os.Stat(aa)
	right, errB := os.Stat(bb)
	return errA == nil && errB == nil && os.SameFile(left, right)
}

func cleanAbsPath(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		return filepath.Clean(abs)
	}
	return filepath.Clean(p)
}
