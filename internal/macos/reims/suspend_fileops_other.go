//go:build !windows

package reims

import "os"

func openStagedSuspendState(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDWR, 0)
}

func renameSuspendFile(oldPath, newPath string) error {
	return os.Rename(oldPath, newPath)
}

// RemoveSuspendFile removes a suspend file if it exists.
func RemoveSuspendFile(path string) error {
	err := os.Remove(path)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}
