//go:build !windows

package rootfs

import (
	"os"
	"path/filepath"
)

// CheckClipboardDrive is a no-op outside Windows drive-letter volumes.
func CheckClipboardDrive(string) error { return nil }

func canonicalExistingPath(name string) (string, error) {
	return filepath.EvalSymlinks(name)
}

// CheckSharedRootPath verifies that root still resolves to canonical.
func CheckSharedRootPath(root *os.Root, canonical string) error {
	resolved, err := filepath.EvalSymlinks(root.Name())
	if err != nil {
		return err
	}
	if resolved != canonical {
		return os.ErrPermission
	}
	expected, err := os.Lstat(canonical)
	if err != nil {
		return err
	}
	opened, err := root.Stat(".")
	if err != nil {
		return err
	}
	if !os.SameFile(opened, expected) {
		return os.ErrPermission
	}
	return nil
}

func checkIrregularEntry(*os.Root, string) error {
	return nil
}

// IsSharedRegularFile reports whether mode describes an ordinary regular file.
func IsSharedRegularFile(mode os.FileMode) bool {
	return mode.IsRegular()
}
