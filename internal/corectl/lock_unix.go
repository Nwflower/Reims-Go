//go:build !windows

package corectl

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/Nwflower/reims-go/internal/filelock"
)

func configBase() (string, error) { return os.UserConfigDir() }
func privateDir(dir string) error { return os.Chmod(dir, 0700) }

func takeLock(dir string) (func(), error) {
	f, err := os.OpenFile(filepath.Join(dir, "core.lock"), os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return nil, err
	}
	ok, err := filelock.TryLock(f)
	if !ok {
		f.Close()
		if err == nil {
			err = ErrAlreadyRunning
		}
		return nil, err
	}
	return func() { filelock.Unlock(f); f.Close() }, nil
}

func lockHeld(dir string) (bool, error) {
	f, err := os.Open(filepath.Join(dir, "core.lock"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	ok, err := filelock.TrySharedLock(f)
	return !ok, err
}
