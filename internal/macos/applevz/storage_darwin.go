//go:build darwin

package applevz

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/filelock"
)

func lockOperations(root, name string) (*os.File, error) {
	if !validName(name) {
		return nil, fmt.Errorf("invalid Apple VM name %q", name)
	}
	dir := filepath.Join(root, ".operations")
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	if err := requireDirectory(dir); err != nil {
		return nil, err
	}
	lock, err := acquireLock(filepath.Join(dir, strings.ToLower(name)), true)
	if err == nil && lock == nil {
		err = fmt.Errorf("another operation is in progress for VM %q", name)
	}
	return lock, err
}

func acquireLock(path string, create bool) (*os.File, error) {
	flags := os.O_RDWR
	if create {
		flags |= os.O_CREATE
	}
	file, err := openRegular(path, flags)
	if err != nil {
		return nil, err
	}
	locked, err := filelock.TryLock(file)
	if err != nil {
		return nil, errors.Join(err, file.Close())
	}
	if err := validateOpened(path, file); err != nil {
		return nil, errors.Join(err, file.Close())
	}
	if !locked {
		return nil, file.Close()
	}
	return file, nil
}
