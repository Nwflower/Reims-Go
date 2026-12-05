//go:build windows

package plugin

import (
	"errors"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

var (
	renameDirFn  = os.Rename
	removeDirFn  = os.RemoveAll
	sleepRetryFn = time.Sleep

	// Real-time antivirus scans of a newly extracted executable can take several seconds.
	renameDirBackoff = []time.Duration{
		50 * time.Millisecond, 100 * time.Millisecond, 150 * time.Millisecond,
		250 * time.Millisecond, 350 * time.Millisecond,
		500 * time.Millisecond, 500 * time.Millisecond, 500 * time.Millisecond,
		500 * time.Millisecond, 500 * time.Millisecond, 500 * time.Millisecond,
		500 * time.Millisecond, 500 * time.Millisecond, 500 * time.Millisecond,
		500 * time.Millisecond,
	}
	removeDirBackoff = []time.Duration{
		50 * time.Millisecond, 100 * time.Millisecond, 200 * time.Millisecond, 400 * time.Millisecond,
	}
)

func renamePackageDir(oldPath, newPath string) error {
	return retryPackageDirLock(renameDirBackoff, func() error {
		return renameDirFn(oldPath, newPath)
	})
}

func removePackageDir(path string) error {
	return retryPackageDirLock(removeDirBackoff, func() error {
		return removeDirFn(path)
	})
}

func isTransientRenameLockErr(err error) bool {
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) ||
		errors.Is(err, windows.ERROR_SHARING_VIOLATION) ||
		errors.Is(err, windows.ERROR_LOCK_VIOLATION)
}

func retryPackageDirLock(backoff []time.Duration, op func() error) error {
	err := op()
	for _, delay := range backoff {
		if !isTransientRenameLockErr(err) {
			break
		}
		sleepRetryFn(delay)
		err = op()
	}
	return err
}
