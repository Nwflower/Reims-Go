//go:build windows

package reims

import (
	"errors"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

var sleepBeforeSuspendFileRetry = time.Sleep

func retrySuspendFileOperation(op func() error) error {
	deadline := time.Now().Add(5 * time.Second)
	delay := 25 * time.Millisecond
	for {
		err := op()
		if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) && !errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			return err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return err
		}
		sleepBeforeSuspendFileRetry(min(delay, remaining))
		delay = min(delay*2, 200*time.Millisecond)
	}
}

func openStagedSuspendState(path string) (*os.File, error) {
	name, err := windowsDiskPath(path)
	if err != nil {
		return nil, err
	}
	var handle windows.Handle
	// DELETE access makes the open wait for the migration writer to release
	// its handle before we measure and sync the file.
	if err := retrySuspendFileOperation(func() error {
		var err error
		handle, err = windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE|windows.DELETE,
			windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
			windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
		return err
	}); err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(handle), path), nil
}

func renameSuspendFile(oldPath, newPath string) error {
	return retrySuspendFileOperation(func() error { return os.Rename(oldPath, newPath) })
}

// RemoveSuspendFile removes a suspend file if it exists.
func RemoveSuspendFile(path string) error {
	err := retrySuspendFileOperation(func() error { return os.Remove(path) })
	if os.IsNotExist(err) {
		return nil
	}
	return err
}
