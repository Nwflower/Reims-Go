package registry

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/filelock"
)

// WithRegistryLock serializes writers in this process and other processes.
// Pass Dir(dataRoot) or an isolated registry directory. Lock order is always
// vms.toml.lock -> vms.lock (ctl's with_extension("lock")) -> Go VM operation
// lock -> ctl VM lock. Never enter a writer while holding any of these locks.
// Callbacks are non-reentrant. Admission to the data root is a separate concern.
// Waiting is bounded by the caller's context or 30 seconds, whichever is sooner.
func WithRegistryLock(ctx context.Context, dir string, fn func() error) error {
	return withLocks(ctx, dir, "", fn)
}

func withLocks(ctx context.Context, dir, vmDir string, fn func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(dir) == "" {
		return errors.New("registry directory is required")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	paths := []string{filepath.Join(dir, "vms.toml.lock"), filepath.Join(dir, "vms.lock")}
	if vmDir != "" {
		paths = append(paths, filepath.Join(vmDir, ".reims-go-vm-operation.lock"), filepath.Join(vmDir, ".reims-ctl-lock"))
	}
	wait, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for _, path := range paths {
		release, err := lockFile(wait, path)
		if err != nil {
			return fmt.Errorf("lock %s: %w", path, err)
		}
		defer release()
	}
	if err := wait.Err(); err != nil {
		return err
	}
	return fn()
}

// Leave lock files in place. A deleted/recreated VM directory may have a new
// lock inode by the time we win the old one, in which case refuse the write.
func lockFile(ctx context.Context, path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	acquired := false
	defer func() {
		if !acquired {
			f.Close()
		}
	}()
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		ok, err := filelock.TryLock(f)
		if err != nil {
			return nil, err
		}
		if ok {
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	held, err := f.Stat()
	if err != nil {
		return nil, err
	}
	current, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !held.Mode().IsRegular() || !os.SameFile(held, current) {
		return nil, errors.New("lock file replaced")
	}
	acquired = true
	return func() { filelock.Unlock(f); f.Close() }, nil
}
