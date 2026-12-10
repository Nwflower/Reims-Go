package reims

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/filelock"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/macos/installer"
)

// DeleteCleanupError reports that a VM was already unregistered from reims-ctl
// before a subsequent cleanup step (such as wiping provisioning media or
// removing leftover directories/overlays) failed.
type DeleteCleanupError struct {
	Message string
	Err     error
}

func (e *DeleteCleanupError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		if e.Err != nil {
			return fmt.Sprintf("%s: %v", e.Message, e.Err)
		}
		return e.Message
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return "VM unregistered, post-delete cleanup failed"
}

func (e *DeleteCleanupError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// VMDeleted reports that the VM was already unregistered before the error occurred.
func (e *DeleteCleanupError) VMDeleted() bool {
	return e != nil
}

var deleteDirRetryDelays = []time.Duration{
	50 * time.Millisecond,
	100 * time.Millisecond,
	150 * time.Millisecond,
	250 * time.Millisecond,
	400 * time.Millisecond,
	600 * time.Millisecond,
	800 * time.Millisecond,
}

func (c *Client) lockDeleteRegistry(ctx context.Context) (func(), error) {
	if c.imagesDir != "" {
		return c.lockCoWRegistry(ctx)
	}
	if c.registryDir == "" {
		return func() {}, nil
	}
	if err := os.MkdirAll(c.registryDir, 0o755); err != nil {
		return nil, err
	}
	wait, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	release, err := filelock.Acquire(wait, filepath.Join(c.registryDir, ".reims-go-delete.lock"), 0)
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		return nil, i18n.NewCodedError(c.Locale, "E_COW_REGISTRY_BUSY", "err.clone.registry_busy", nil, err)
	}
	return release, err
}

func (c *Client) deleteWithCoW(ctx context.Context, name string, keepFiles bool, stdout io.Writer, removeVM func() error) error {
	if keepFiles {
		return c.deleteKeepFiles(ctx, name, removeVM)
	}
	return c.deleteFull(ctx, name, stdout, removeVM)
}

func (c *Client) deleteKeepFiles(ctx context.Context, name string, removeVM func() error) error {
	if c.registryDir == "" {
		if c.imagesDir != "" {
			registry, err := c.lockDeleteRegistry(ctx)
			if err != nil {
				return err
			}
			defer registry()
		}
		return removeVM()
	}

	vms, err := readRegisteredVMs(c.registryDir)
	if err != nil {
		return err
	}
	vm := findRegisteredVM(vms, name)
	var lockedKeys map[string]bool
	if c.imagesDir != "" && vm.Directory != "" {
		if provPath := installer.ProvisionImagePath(vm.Directory); provPath != "" {
			release, keys, err := c.lockCoWDisksWithKeys(ctx, provPath)
			if err != nil {
				return err
			}
			defer release()
			lockedKeys = keys
		}
	}

	registry, err := c.lockDeleteRegistry(ctx)
	if err != nil {
		return err
	}
	defer registry()

	vms, err = readRegisteredVMs(c.registryDir)
	if err != nil {
		return err
	}
	current := findRegisteredVM(vms, name)
	if vm.Directory != current.Directory {
		return fmt.Errorf("VM %s changed while waiting to delete it", name)
	}
	if vm.Directory == "" || c.dirUsedByOtherVM(vms, name, vm.Directory) {
		return removeVM()
	}

	provisionPath := installer.ProvisionImagePath(vm.Directory)
	_, provErr := os.Lstat(provisionPath)
	if provErr != nil && !errors.Is(provErr, os.ErrNotExist) {
		return fmt.Errorf("inspect provisioning media %s: %w", provisionPath, provErr)
	}
	if provErr == nil && c.imagesDir != "" {
		if err := verifyLockedDiskKeys(lockedKeys, provisionPath); err != nil {
			return fmt.Errorf("VM %s provisioning media changed while waiting to delete it: %w", name, err)
		}
		image := newDiskMatch(provisionPath)
		if err := c.checkCoWBackingUse(vms, name, image.matches); err != nil {
			return err
		}
	}

	if err := removeVM(); err != nil {
		return err
	}
	if c.imagesDir != "" {
		if err := verifyLockedDiskKeys(lockedKeys, provisionPath); err != nil {
			return &DeleteCleanupError{
				Message: fmt.Sprintf("VM %s unregistered, failed to wipe provisioning media", name),
				Err:     err,
			}
		}
	}
	if err := installer.SecureRemoveProvisionImage(vm.Directory); err != nil {
		return &DeleteCleanupError{
			Message: fmt.Sprintf("VM %s unregistered, failed to wipe provisioning media", name),
			Err:     err,
		}
	}
	return nil
}

func (c *Client) deleteFull(ctx context.Context, name string, stdout io.Writer, removeVM func() error) error {
	if c.registryDir == "" {
		return removeVM()
	}

	vms, err := readRegisteredVMs(c.registryDir)
	if err != nil {
		return err
	}
	vm := findRegisteredVM(vms, name)
	var disk, managedPath string
	var lockedKeys map[string]bool
	if c.imagesDir != "" {
		disk, managedPath = c.deletionDisk(vm)
		var lockPaths []string
		if disk != "" {
			lockPaths = append(lockPaths, disk)
		}
		if vm.Directory != "" {
			if provPath := installer.ProvisionImagePath(vm.Directory); provPath != "" {
				lockPaths = append(lockPaths, provPath)
			}
		}
		release, keys, err := c.lockCoWDisksWithKeys(ctx, lockPaths...)
		if err != nil {
			return err
		}
		defer release()
		lockedKeys = keys
	}

	registry, err := c.lockDeleteRegistry(ctx)
	if err != nil {
		return err
	}
	defer registry()
	vms, err = readRegisteredVMs(c.registryDir)
	if err != nil {
		return err
	}
	current := findRegisteredVM(vms, name)
	if vm.Directory != current.Directory {
		return fmt.Errorf("VM %s changed while waiting to delete it", name)
	}
	if vm.Directory == "" {
		return removeVM()
	}
	if c.imagesDir != "" {
		if currentDisk, currentManaged := c.deletionDisk(current); currentDisk != disk || currentManaged != managedPath {
			return fmt.Errorf("VM %s changed its disk while waiting to delete it", name)
		}
	}

	// The upstream tool only removes a directory containing vm.toml. A
	// broken (but present) config still needs a directory containment check.
	_, cfgErr := os.Stat(filepath.Join(vm.Directory, "vm.toml"))
	if cfgErr != nil && !errors.Is(cfgErr, os.ErrNotExist) {
		return cfgErr
	}
	hadConfig := cfgErr == nil
	provisionPath := installer.ProvisionImagePath(vm.Directory)
	var overlay diskMatch
	if c.imagesDir != "" {
		overlay = newDiskMatch(managedPath)
		vmDir := canonicalPath(vm.Directory)
		var provMatch diskMatch
		if hadConfig {
			if _, provErr := os.Lstat(provisionPath); provErr == nil {
				provMatch = newDiskMatch(provisionPath)
			}
		}
		match := func(path string) bool {
			return overlay.matches(path) || (hadConfig && (provMatch.matches(path) ||
				pathInDirectory(vm.Directory, path) || pathInDirectory(vmDir, canonicalPath(path))))
		}
		if err := c.checkCoWBackingUse(vms, name, match); err != nil {
			return err
		}
	}

	if hadConfig && c.dirUsedByOtherVM(vms, name, vm.Directory) {
		return fmt.Errorf("VM directory %s is used by another registered VM", vm.Directory)
	}
	if hadConfig {
		if c.imagesDir != "" {
			if err := verifyLockedDiskKeys(lockedKeys, provisionPath); err != nil {
				return fmt.Errorf("VM %s provisioning media changed while waiting to delete it: %w", name, err)
			}
		}
		if err := installer.SecureRemoveProvisionImage(vm.Directory); err != nil {
			return fmt.Errorf("wipe provisioning media for %s: %w", name, err)
		}
	}

	removeErr := removeVM()
	// Upstream `reims-ctl delete` writes vms.toml before calling remove_dir_all
	// without retries (reims-vgpu 2df30ff cli.rs:1049-1060). On Windows, a brief
	// sharing violation or NTFS delete-pending state can leave the directory behind
	// after unregistration, blocking a subsequent create of the same VM name.
	if hadConfig {
		_, statErr := os.Stat(vm.Directory)
		dirExists := !errors.Is(statErr, os.ErrNotExist)
		if removeErr != nil || dirExists {
			afterVMs, regErr := readRegisteredVMs(c.registryDir)
			unregistered := regErr == nil && findRegisteredVM(afterVMs, name).Directory == ""
			if !unregistered {
				if removeErr != nil {
					return removeErr
				}
				return nil
			}
			if dirExists {
				if c.dirUsedByOtherVM(afterVMs, name, vm.Directory) {
					if removeErr != nil {
						return &DeleteCleanupError{Err: removeErr}
					}
				} else if cleanupErr := removeVMDirWithRetry(ctx, vm.Directory); cleanupErr == nil {
					if removeErr != nil && stdout != nil {
						_, _ = fmt.Fprintf(stdout, "Removed remaining VM directory %s after retry\n", vm.Directory)
					}
					// In upstream reims-vgpu 2df30ff cli.rs:1049-1060, remove_dir_all is
					// the only step after vms.toml is saved; once the leftover directory
					// is cleanly removed, the transient remove_dir_all error is recovered
					// unless the caller canceled ctx.
					if ctx.Err() == nil {
						removeErr = nil
					}
				} else if removeErr != nil {
					removeErr = fmt.Errorf("%w (VM unregistered, failed to remove %s: %v)", removeErr, vm.Directory, cleanupErr)
				} else {
					removeErr = fmt.Errorf("remove %s: %w", vm.Directory, cleanupErr)
				}
			}
			// If !dirExists && removeErr != nil, preserve removeErr instead of
			// masking a failure that happened after the directory was already gone.
			if managedPath != "" && !c.hasOtherDiskOwner(afterVMs, name, overlay) {
				if err := os.Remove(managedPath); err != nil && !errors.Is(err, os.ErrNotExist) {
					removeErr = errors.Join(removeErr, fmt.Errorf("remove clone disk %s: %w", managedPath, err))
				}
			}
			if removeErr != nil {
				return &DeleteCleanupError{Err: removeErr}
			}
			return nil
		}
	} else if removeErr != nil {
		return removeErr
	}

	if managedPath != "" && !c.hasOtherDiskOwner(vms, name, overlay) {
		if err := os.Remove(managedPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return &DeleteCleanupError{
				Message: fmt.Sprintf("remove clone disk %s", managedPath),
				Err:     err,
			}
		}
	}
	return nil
}

func (c *Client) dirUsedByOtherVM(vms []driver.VMInfo, excludeName, dir string) bool {
	absDir := canonicalPath(dir)
	for _, vm := range vms {
		if vm.Name == excludeName {
			continue
		}
		if pathOwnedInside(dir, absDir, vm.Directory) {
			return true
		}
		for _, owned := range vmOwnedFiles(vm.Directory) {
			if pathOwnedInside(dir, absDir, owned) {
				return true
			}
		}
		if c.imagesDir != "" {
			if disk := c.registeredDisk(vm); disk != "" && pathOwnedInside(dir, absDir, disk) {
				return true
			}
		}
	}
	return false
}

func pathOwnedInside(dir, canonicalDir, candidate string) bool {
	if candidate == "" || IsWindowsRawDevicePath(candidate) {
		return false
	}
	absDir := dir
	if abs, err := filepath.Abs(dir); err == nil {
		absDir = abs
	}
	absCandidate := candidate
	if abs, err := filepath.Abs(candidate); err == nil {
		absCandidate = abs
	}
	canonCandidate := canonicalPath(candidate)
	return sameDiskPath(absCandidate, absDir) ||
		sameDiskPath(canonCandidate, canonicalDir) ||
		pathInDirectory(absDir, absCandidate) ||
		pathInDirectory(canonicalDir, canonCandidate)
}

func canonicalPath(path string) string {
	if path == "" || IsWindowsRawDevicePath(path) {
		return absoluteDiskPath(path)
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return real
	}
	cur := path
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return path
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			slices.Reverse(tail)
			return filepath.Join(append([]string{real}, tail...)...)
		}
	}
}

func verifyLockedDiskKeys(locked map[string]bool, path string) error {
	if path == "" {
		return nil
	}
	keys, err := cowDiskLockKeys(path)
	if err != nil {
		return err
	}
	for _, key := range keys {
		if !locked[key] {
			return fmt.Errorf("disk lock key changed for %s", path)
		}
	}
	return nil
}

func removeVMDirWithRetry(ctx context.Context, dir string) error {
	var lastErr error
	for attempt := 0; attempt <= len(deleteDirRetryDelays); attempt++ {
		if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
			return nil
		}
		err := os.RemoveAll(dir)
		if err == nil {
			if _, statErr := os.Stat(dir); errors.Is(statErr, os.ErrNotExist) {
				return nil
			}
			err = fmt.Errorf("directory still present after removal: %s", dir)
		} else if errors.Is(err, os.ErrPermission) {
			makeTreeWritable(dir)
			if retryErr := os.RemoveAll(dir); retryErr == nil {
				if _, statErr := os.Stat(dir); errors.Is(statErr, os.ErrNotExist) {
					return nil
				}
				err = fmt.Errorf("directory still present after removal: %s", dir)
			} else {
				err = retryErr
			}
		}
		lastErr = err
		if attempt == len(deleteDirRetryDelays) {
			break
		}
		delay := deleteDirRetryDelays[attempt]
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return errors.Join(lastErr, ctx.Err())
		case <-timer.C:
		}
	}
	return lastErr
}

func makeTreeWritable(dir string) {
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.Type()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			_ = os.Chmod(p, 0o700)
		} else {
			_ = os.Chmod(p, 0o600)
		}
		return nil
	})
}
