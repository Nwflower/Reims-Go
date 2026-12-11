package reims

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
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
	registry, err := c.lockDeleteRegistry(ctx)
	if err != nil {
		return err
	}
	if c.registryDir == "" {
		defer registry()
		return removeVM()
	}
	vms, err := readRegisteredVMs(c.registryDir)
	if err != nil {
		registry()
		return err
	}
	vm := findRegisteredVM(vms, name)
	if vm.Directory == "" || c.dirUsedByOtherVM(vms, name, vm.Directory) {
		defer registry()
		return removeVM()
	}
	directory, err := captureDeleteDirectory(vm.Directory)
	registry()
	if err != nil {
		return err
	}

	provisionPath := installer.ProvisionImagePath(vm.Directory)
	release, states, err := c.lockCoWDisksWithStates(ctx, provisionPath)
	if err != nil {
		return err
	}
	defer release()
	registry, err = c.lockDeleteRegistry(ctx)
	if err != nil {
		return err
	}
	defer registry()
	vms, err = readRegisteredVMs(c.registryDir)
	if err != nil {
		return err
	}
	if vm.Directory != findRegisteredVM(vms, name).Directory {
		return fmt.Errorf("VM %s changed while waiting to delete it", name)
	}
	if c.dirUsedByOtherVM(vms, name, vm.Directory) {
		return removeVM()
	}

	if err := verifyDeleteDirectory(vm.Directory, directory); err != nil {
		return err
	}
	if err := verifyLockedDisk(states, provisionPath); err != nil {
		return fmt.Errorf("VM %s provisioning media changed while waiting to delete it: %w", name, err)
	}
	image := states[provisionPath].file
	if image.Exists && c.imagesDir != "" {
		if err := c.checkCoWBackingUse(vms, name, newDiskMatch(provisionPath).matches); err != nil {
			return err
		}
	}
	if err := removeVM(); err != nil {
		return err
	}
	if err := installer.SecureRemoveCheckedProvisionImage(vm.Directory, directory, image); err != nil {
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
	disk, managedPath := c.deletionDisk(vm)
	var provisionPath string
	var directory installer.ProvisionFileState
	if vm.Directory != "" {
		provisionPath = installer.ProvisionImagePath(vm.Directory)
		directory, err = captureDeleteDirectory(vm.Directory)
		if err != nil {
			return err
		}
	}
	release, states, err := c.lockCoWDisksWithStates(ctx, disk, provisionPath)
	if err != nil {
		return err
	}
	defer release()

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
	if currentDisk, currentManaged := c.deletionDisk(current); currentDisk != disk || currentManaged != managedPath {
		return fmt.Errorf("VM %s changed its disk while waiting to delete it", name)
	}

	// The upstream tool only removes a directory containing vm.toml. A
	// broken (but present) config still needs a directory containment check.
	_, cfgErr := os.Stat(filepath.Join(vm.Directory, "vm.toml"))
	if cfgErr != nil && !errors.Is(cfgErr, os.ErrNotExist) {
		return cfgErr
	}
	hadConfig := cfgErr == nil
	if err := verifyDeleteDirectory(vm.Directory, directory); err != nil {
		return err
	}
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
	if err := verifyLockedDisk(states, disk); err != nil {
		return fmt.Errorf("VM %s system disk changed while waiting to delete it: %w", name, err)
	}
	var provisionWiped bool
	if hadConfig {
		if err := verifyLockedDisk(states, provisionPath); err != nil {
			return fmt.Errorf("VM %s provisioning media changed while waiting to delete it: %w", name, err)
		}
		provisionWiped, err = installer.WipeCheckedProvisionMedia(vm.Directory, directory, states[provisionPath].file)
		if err != nil {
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
				if removeErr != nil && provisionWiped {
					return fmt.Errorf("%w (provisioning media was already wiped)", removeErr)
				}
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

func captureDeleteDirectory(path string) (installer.ProvisionFileState, error) {
	resolved, err := installer.ResolveProvisionDirectory(path)
	if errors.Is(err, os.ErrNotExist) {
		return installer.ProvisionFileState{}, nil
	}
	if err != nil {
		return installer.ProvisionFileState{}, err
	}
	return captureFileState(resolved)
}

func verifyDeleteDirectory(path string, expected installer.ProvisionFileState) error {
	current, err := captureDeleteDirectory(path)
	if err != nil {
		return err
	}
	if current != expected {
		return fmt.Errorf("VM directory %s changed while waiting to delete it", path)
	}
	return nil
}

func (c *Client) dirUsedByOtherVM(vms []driver.VMInfo, excludeName, dir string) bool {
	resolvedDir := canonicalPath(dir)
	for _, vm := range vms {
		if vm.Name == excludeName {
			continue
		}
		if pathOwnedInside(resolvedDir, vm.Directory) {
			return true
		}
		for _, owned := range vmOwnedFiles(vm.Directory) {
			if pathOwnedInside(resolvedDir, owned) {
				return true
			}
		}
		if c.imagesDir != "" {
			if disk := c.registeredDisk(vm); disk != "" && pathOwnedInside(resolvedDir, disk) {
				return true
			}
		}
	}
	return false
}

func pathOwnedInside(resolvedDir, candidate string) bool {
	return candidate != "" && !IsWindowsRawDevicePath(candidate) &&
		pathInDirectory(resolvedDir, canonicalPath(candidate))
}

func canonicalPath(path string) string {
	if path == "" || IsWindowsRawDevicePath(path) {
		return path
	}
	path = filepath.FromSlash(path)
	if !filepath.IsAbs(path) {
		if wd, err := os.Getwd(); err == nil {
			path = resolveVMConfigPath(wd, path)
		}
	}
	path = prepareCanonicalPath(path)
	// Find the existing prefix without cleaning away a symlink followed by '..'.
	rootEnd := len(filepath.VolumeName(path))
	if rootEnd < len(path) && os.IsPathSeparator(path[rootEnd]) {
		rootEnd++
	}
	for end := len(path); end >= rootEnd && end > 0; {
		if real, err := evalVMPathSymlinks(path[:end]); err == nil {
			return filepath.Join(real, strings.TrimLeft(path[end:], string(filepath.Separator)))
		}
		if end == rootEnd {
			break
		}
		end = max(rootEnd, strings.LastIndexByte(path[:end], filepath.Separator))
	}
	return filepath.Clean(path)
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
