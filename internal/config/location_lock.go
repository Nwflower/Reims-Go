package config

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"

	"github.com/Nwflower/reims-go/internal/filelock"
	"github.com/Nwflower/reims-go/internal/i18n"
)

// DataRootLockFile coordinates layout upgrades, folder moves and explicit CLI access.
const DataRootLockFile = ".reims-go.lock"

// MigrationBusy explains why an operation must wait for the new location.
func MigrationBusy(loc i18n.Locale) error {
	return i18n.NewCodedError(loc, "E_DATAROOT_MIGRATING", "err.dataroot.migrating", nil, nil)
}

// LockForUse holds the selected data folder in place until an operation returns.
func LockForUse(loc i18n.Locale) (func(), error) {
	return LockForUseAt(LocationPath(), loc)
}

// LockForUseAt protects a location pointer selected by another process.
// Pass the pointer path, not the data directory or the lock file.
func LockForUseAt(path string, loc i18n.Locale) (func(), error) {
	return lockLocation(path, filelock.TrySharedLock, MigrationBusy(loc))
}

// LockForMigration excludes new operations on both sides of the location switch.
func LockForMigration(loc i18n.Locale) (func(), error) {
	return lockLocation(LocationPath(), filelock.TryLock, i18n.NewCodedError(loc, "E_DATAROOT_BUSY", "err.dataroot.in_use", nil, nil))
}

func lockLocation(path string, try func(*os.File) (bool, error), busy error) (func(), error) {
	if path == "" {
		return nil, errors.New("no user config directory")
	}
	// Keep a stable inode beside the pointer, including when the data root changes.
	f, err := openLocationLock(path + ".lock")
	if err != nil {
		return nil, err
	}
	return lockFile(f, try, busy)
}

// LockDataFolder locks a file inside the actual directory, including when it is
// reached through a path alias or without access to the user's location pointer.
func LockDataFolder(root *os.Root, exclusive bool, busy error) (func(), error) {
	f, err := root.Open(DataRootLockFile)
	if errors.Is(err, os.ErrNotExist) {
		f, err = root.OpenFile(DataRootLockFile, os.O_CREATE|os.O_RDWR, 0o600)
	}
	if err != nil {
		return nil, err
	}
	if exclusive {
		return lockFile(f, filelock.TryLock, busy)
	}
	return lockFile(f, filelock.TrySharedLock, busy)
}

func lockFile(f *os.File, try func(*os.File) (bool, error), busy error) (func(), error) {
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
