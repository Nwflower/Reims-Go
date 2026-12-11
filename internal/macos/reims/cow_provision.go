package reims

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Nwflower/reims-go/internal/config"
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

// VMUnregistered reports that the VM entry has already been removed from the
// registry even though post-delete cleanup returned an error.
func (e *DeleteCleanupError) VMUnregistered() bool {
	return e != nil
}

func hasProvisionArtifacts(vmDir string) bool {
	if vmDir == "" {
		return false
	}
	if _, err := os.Lstat(installer.ProvisionImagePath(vmDir)); err == nil {
		return true
	}
	return installer.HasProvisionStagedMarker(vmDir) ||
		installer.HasProvisionReadyMarker(vmDir) ||
		installer.HasProvisionWipePending(vmDir)
}

func pathMatchesOrInsideDir(dir, absDir string, dirInfo os.FileInfo, target string) bool {
	if target == "" || IsWindowsRawDevicePath(target) {
		return false
	}
	absTarget := absoluteDiskPath(target)
	if sameDiskPath(target, dir) || sameDiskPath(absTarget, absDir) ||
		pathInDirectory(dir, target) || pathInDirectory(absDir, absTarget) {
		return true
	}
	if _, ok := config.RelativeDataPath(absDir, absTarget); ok {
		return true
	}
	if _, ok := config.RelativeDataPath(dir, target); ok {
		return true
	}
	if dirInfo != nil {
		for _, candidate := range []string{target, absTarget} {
			cur := filepath.Clean(candidate)
			for {
				if info, err := os.Stat(cur); err == nil && os.SameFile(dirInfo, info) {
					return true
				}
				parent := filepath.Dir(cur)
				if parent == cur {
					break
				}
				cur = parent
			}
		}
	}
	return false
}

func (c *Client) checkNotRunningBeforeDelete(ctx context.Context, name string) error {
	if c.Binary == "" {
		return nil
	}
	if list, err := c.List(ctx); err == nil {
		for _, vm := range list {
			if vm.Name == name && (vm.State == "running" || vm.PID != nil) {
				return fmt.Errorf("VM %s is running: stop it first", name)
			}
		}
		return nil
	}
	if det, err := c.Show(ctx, name); err == nil && det.State == "running" {
		return fmt.Errorf("VM %s is running: stop it first", name)
	}
	return nil
}

func (c *Client) resolveVMDirForProvisionCleanup(ctx context.Context, name string) string {
	if c.registryDir != "" {
		if vms, err := readRegisteredVMs(c.registryDir); err == nil {
			if dir := findRegisteredVM(vms, name).Directory; dir != "" {
				return dir
			}
		}
	}
	if c.Binary != "" {
		if det, err := c.Show(ctx, name); err == nil && det.Directory != "" {
			return det.Directory
		}
	}
	return ""
}

func (c *Client) deleteKeepFilesWithCoW(ctx context.Context, name string, removeVM func() error) error {
	if c.imagesDir != "" || c.registryDir != "" {
		registry, err := c.lockDeleteRegistry(ctx)
		if err != nil {
			return err
		}
		defer registry()
	}
	vmDir := c.resolveVMDirForProvisionCleanup(ctx, name)
	removeErr := removeVM()
	if c.registryDir != "" {
		afterVMs, regErr := readRegisteredVMs(c.registryDir)
		if regErr != nil {
			if removeErr != nil {
				return removeErr
			}
			return &DeleteCleanupError{Message: "VM unregistered, failed to re-read registry before wiping provisioning media", Err: regErr}
		}
		if findRegisteredVM(afterVMs, name).Directory != "" {
			return removeErr
		}
		var cleanupErr error
		if vmDir != "" && !c.dirUsedByOtherVM(afterVMs, name, vmDir) && hasProvisionArtifacts(vmDir) {
			if err := installer.SecureRemoveProvisionImage(vmDir); err != nil {
				cleanupErr = &DeleteCleanupError{Message: "VM unregistered, failed to wipe provisioning media", Err: err}
			}
		}
		if removeErr != nil || cleanupErr != nil {
			return wrapPostUnregisterError(errors.Join(removeErr, cleanupErr))
		}
		return nil
	}
	if removeErr != nil {
		return removeErr
	}
	if vmDir == "" || !hasProvisionArtifacts(vmDir) {
		return nil
	}
	if err := installer.SecureRemoveProvisionImage(vmDir); err != nil {
		return &DeleteCleanupError{Message: "VM unregistered, failed to wipe provisioning media", Err: err}
	}
	return nil
}

// finishNoConfigDelete handles full delete when vm.toml is missing: upstream
// reims-ctl leaves the directory on disk, so provisioning media is wiped only
// after confirming unregistration and directory exclusivity.
func (c *Client) finishNoConfigDelete(name, vmDir, managedPath string, overlay diskMatch, removeErr error) error {
	afterVMs, regErr := readRegisteredVMs(c.registryDir)
	if regErr != nil {
		if removeErr != nil {
			return removeErr
		}
		return &DeleteCleanupError{Message: "VM unregistered, failed to re-read registry before post-delete cleanup", Err: regErr}
	}
	if findRegisteredVM(afterVMs, name).Directory != "" {
		return removeErr
	}
	var cleanupErr error
	if vmDir != "" && !c.dirUsedByOtherVM(afterVMs, name, vmDir) && hasProvisionArtifacts(vmDir) {
		if err := installer.SecureRemoveProvisionImage(vmDir); err != nil {
			cleanupErr = &DeleteCleanupError{Message: "VM unregistered, failed to wipe provisioning media", Err: err}
		}
	}
	if managedPath != "" && !c.hasOtherDiskOwner(afterVMs, name, overlay) {
		if err := os.Remove(managedPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			cleanupErr = errors.Join(cleanupErr, fmt.Errorf("remove clone disk %s: %w", managedPath, err))
		}
	}
	if removeErr != nil || cleanupErr != nil {
		return wrapPostUnregisterError(errors.Join(removeErr, cleanupErr))
	}
	return nil
}

func (c *Client) wipeProvisionBeforeFullDelete(vmDir string) (bool, error) {
	if !hasProvisionArtifacts(vmDir) {
		return false, nil
	}
	if st, err := os.Lstat(installer.ProvisionImagePath(vmDir)); err == nil && st.IsDir() {
		// Not a regular credential image; clear markers and let removeVM remove
		// the VM directory rather than permanently blocking full deletion.
		installer.ClearProvisionStagedMarker(vmDir)
		installer.ClearProvisionReadyMarker(vmDir)
		return false, nil
	}
	if err := installer.SecureRemoveProvisionImage(vmDir); err != nil {
		return false, fmt.Errorf("wipe provisioning image before delete: %w", err)
	}
	return true, nil
}

func wrapPostUnregisterError(err error) error {
	if err == nil {
		return nil
	}
	var cleanupErr *DeleteCleanupError
	if errors.As(err, &cleanupErr) {
		return err
	}
	return &DeleteCleanupError{Err: err}
}

func (c *Client) deleteFullWithoutRegistry(ctx context.Context, name string, removeVM func() error) error {
	vmDir := c.resolveVMDirForProvisionCleanup(ctx, name)
	hadConfig := false
	if vmDir != "" {
		if _, err := os.Stat(filepath.Join(vmDir, "vm.toml")); err == nil {
			hadConfig = true
		}
	}
	wipedProvision := false
	if hadConfig && vmDir != "" && hasProvisionArtifacts(vmDir) {
		if err := c.checkNotRunningBeforeDelete(ctx, name); err != nil {
			return err
		}
		var err error
		wipedProvision, err = c.wipeProvisionBeforeFullDelete(vmDir)
		if err != nil {
			return err
		}
	}
	if err := removeVM(); err != nil {
		if wipedProvision {
			return fmt.Errorf("%w (provisioning media already wiped)", err)
		}
		return err
	}
	if !hadConfig && vmDir != "" && hasProvisionArtifacts(vmDir) {
		if err := installer.SecureRemoveProvisionImage(vmDir); err != nil {
			return &DeleteCleanupError{Message: "VM unregistered, failed to wipe provisioning media", Err: err}
		}
	}
	return nil
}
