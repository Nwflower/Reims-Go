package config

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"

	"github.com/Nwflower/reims-go/internal/filelock"
	"github.com/Nwflower/reims-go/internal/i18n"
)

// MigrationBusy explains why an operation must wait for the new location.
func MigrationBusy(loc i18n.Locale) error {
	return i18n.NewCodedError(loc, "E_DATAROOT_MIGRATING", "err.dataroot.migrating", nil, nil)
}

// LockForUse holds the selected data folder in place until an operation returns.
func LockForUse(loc i18n.Locale) (func(), error) {
	return lockLocation(filelock.TrySharedLock, MigrationBusy(loc))
}

// LockForMigration excludes new operations on both sides of the location switch.
func LockForMigration(loc i18n.Locale) (func(), error) {
	return lockLocation(filelock.TryLock, i18n.NewCodedError(loc, "E_DATAROOT_BUSY", "err.dataroot.in_use", nil, nil))
}

func lockLocation(try func(*os.File) (bool, error), busy error) (func(), error) {
	path := LocationPath()
	if path == "" {
		return nil, errors.New("no user config directory")
	}
	// Keep a stable inode beside the pointer, including when the data root changes.
	f, err := openLocationLock(path + ".lock")
	if err != nil {
		return nil, err
	}
	ok, err := try(f)
	if !ok {
		f.Close()
		if err != nil {
			return nil, err
		}
		return nil, busy
	}
	return func() { filelock.Unlock(f); f.Close() }, nil
}

func openLocationLock(path string) (*os.File, error) {
	// LockFileEx accepts a read handle for both lock modes. The lock file's
	// contents never change, even when the selected folder does.
	if runtime.GOOS == "windows" {
		f, err := os.Open(path)
		if !errors.Is(err, os.ErrNotExist) {
			return f, err
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	return os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
}
