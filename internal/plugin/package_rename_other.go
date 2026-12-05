//go:build !windows

package plugin

import "os"

func renamePackageDir(oldPath, newPath string) error {
	return os.Rename(oldPath, newPath)
}

func removePackageDir(path string) error {
	return os.RemoveAll(path)
}

func isTransientRenameLockErr(error) bool {
	return false
}
