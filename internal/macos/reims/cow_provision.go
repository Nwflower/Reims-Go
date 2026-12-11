package reims

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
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

func (c *Client) dirUsedByOtherVM(vms []driver.VMInfo, excludeName, dir string) bool {
	absDir := absoluteDiskPath(dir)
	dirInfo, _ := os.Stat(dir)
	for _, vm := range vms {
		if vm.Name == excludeName {
			continue
		}
		if pathMatchesOrInsideDir(dir, absDir, dirInfo, vm.Directory) {
			return true
		}
		var disk string
		if c.imagesDir != "" {
			disk = c.registeredDisk(vm)
		} else if d, err := vmSystemDisk(vm.Directory); err == nil {
			disk = d
		}
		if disk != "" && pathMatchesOrInsideDir(dir, absDir, dirInfo, disk) {
			return true
		}
		if doc, err := ReadVMToml(vm.Directory); err == nil {
			for _, aux := range doc.AuxiliaryFilePaths(vm.Directory) {
				if pathMatchesOrInsideDir(dir, absDir, dirInfo, aux) {
					return true
				}
			}
		}
	}
	return false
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

func hasLivePIDFile(vmDir string) bool {
	if vmDir == "" {
		return false
	}
	raw, err := os.ReadFile(filepath.Join(vmDir, "qemu.pid"))
	if err != nil {
		return false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		return false
	}
	return isProcessAlive(pid)
}

// checkCanPreWipeBeforeFullDelete verifies that the target VM is not running
// and reports whether it is safe to wipe provisioning media before invoking
// reims-ctl delete. When qemu.pid points to a live (or inaccessible) process
// without authoritative reims-ctl confirmation, pre-wipe is skipped rather than
// rejecting outright so a stale reused PID never blocks deleting a stopped VM.
func (c *Client) checkCanPreWipeBeforeFullDelete(ctx context.Context, name, vmDir string) (bool, error) {
	pidLive := hasLivePIDFile(vmDir)
	if c.Binary == "" {
		return !pidLive, nil
	}
	list, err := c.List(ctx)
	if err != nil {
		det, serr := c.Show(ctx, name)
		if serr != nil {
			// Status probe failed; do not wipe provisioning media before
			// reims-ctl delete can validate the VM.
			return false, nil
		}
		if det.State == "running" {
			return false, fmt.Errorf("VM %s is running: stop it first", name)
		}
		if det.State == "broken" || pidLive {
			return false, nil
		}
		return true, nil
	}
	for _, vm := range list {
		if vm.Name != name {
			continue
		}
		if vm.State == "running" || vm.PID != nil {
			return false, fmt.Errorf("VM %s is running: stop it first", name)
		}
		if vm.State == "broken" || pidLive {
			return false, nil
		}
		return true, nil
	}
	return false, nil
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
		if list, err := c.List(ctx); err == nil {
			for _, item := range list {
				if item.Name == name && item.Dir != "" {
					return item.Dir
				}
			}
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
		if c.Binary != "" {
			if list, listErr := c.List(ctx); listErr == nil {
				stillRegistered := false
				vms := make([]driver.VMInfo, 0, len(list))
				for _, item := range list {
					if item.Name == name {
						stillRegistered = true
					}
					vms = append(vms, driver.VMInfo{Name: item.Name, Directory: item.Dir})
				}
				if !stillRegistered {
					var cleanupErr error
					if vmDir != "" && hasProvisionArtifacts(vmDir) && !c.dirUsedByOtherVM(vms, name, vmDir) {
						if err := installer.SecureRemoveProvisionImage(vmDir); err != nil {
							cleanupErr = &DeleteCleanupError{Message: "VM unregistered, failed to wipe provisioning media", Err: err}
						}
					}
					return wrapPostUnregisterError(errors.Join(removeErr, cleanupErr))
				}
			}
		}
		return removeErr
	}
	if vmDir == "" || !hasProvisionArtifacts(vmDir) {
		return nil
	}
	if c.Binary == "" {
		return &DeleteCleanupError{Message: "VM unregistered, cannot verify directory exclusivity without registry or binary before wiping provisioning media"}
	}
	list, err := c.List(ctx)
	if err != nil {
		return &DeleteCleanupError{Message: "VM unregistered, failed to verify directory exclusivity before wiping provisioning media", Err: err}
	}
	vms := make([]driver.VMInfo, 0, len(list))
	for _, item := range list {
		if item.Name == name {
			return fmt.Errorf("VM %s is still registered after delete", name)
		}
		vms = append(vms, driver.VMInfo{Name: item.Name, Directory: item.Dir})
	}
	if c.dirUsedByOtherVM(vms, name, vmDir) {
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
		// Not a regular credential image at the primary filename; clear markers
		// and still wipe any leftover staged Unix wipe files before letting
		// removeVM delete the VM directory.
		installer.ClearProvisionStagedMarker(vmDir)
		installer.ClearProvisionReadyMarker(vmDir)
		if installer.HasUnwipedProvisionMedia(vmDir) {
			if err := installer.WipeStagedProvisionMedia(vmDir); err != nil {
				return false, fmt.Errorf("wipe staged provisioning image before delete: %w", err)
			}
			return true, nil
		}
		return false, nil
	}
	if err := installer.SecureRemoveProvisionImage(vmDir); err != nil {
		return false, fmt.Errorf("wipe provisioning image before delete: %w", err)
	}
	return true, nil
}

func retryWipeProvision(vmDir string) error {
	return installer.SecureRemoveProvisionImage(vmDir)
}

func hasRegularProvisionImage(vmDir string) bool {
	return installer.HasUnwipedProvisionMedia(vmDir)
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
	canPreWipe := false
	if hadConfig && vmDir != "" && hasProvisionArtifacts(vmDir) && c.Binary != "" {
		pidLive := hasLivePIDFile(vmDir)
		if list, err := c.List(ctx); err == nil {
			vms := make([]driver.VMInfo, 0, len(list))
			targetOK := false
			for _, item := range list {
				if item.Name == name {
					if item.State == "running" || item.PID != nil {
						return fmt.Errorf("VM %s is running: stop it first", name)
					}
					targetOK = item.State != "broken" && !pidLive
				}
				vms = append(vms, driver.VMInfo{Name: item.Name, Directory: item.Dir})
			}
			if targetOK && !c.dirUsedByOtherVM(vms, name, vmDir) {
				canPreWipe = true
			}
		}
	}
	var preWipeErr error
	activeRemove := removeVM
	usedKeepFilesFallback := false
	if canPreWipe {
		wipedProvision, preWipeErr = c.wipeProvisionBeforeFullDelete(vmDir)
		if preWipeErr != nil && hasRegularProvisionImage(vmDir) {
			return preWipeErr
		}
	} else if (hadConfig && vmDir != "" && hasRegularProvisionImage(vmDir)) || (vmDir == "" && c.Binary != "") {
		if c.Binary != "" {
			usedKeepFilesFallback = true
			activeRemove = func() error {
				return c.run(ctx, nil, nil, BuildDeleteArgs(name, true)...)
			}
		} else {
			return fmt.Errorf("cannot safely delete VM %s without registry while unwiped provisioning media remains", name)
		}
	}
	removeErr := activeRemove()
	if removeErr != nil {
		if c.Binary != "" {
			if list, listErr := c.List(ctx); listErr == nil {
				stillRegistered := false
				vms := make([]driver.VMInfo, 0, len(list))
				for _, item := range list {
					if item.Name == name {
						stillRegistered = true
					}
					vms = append(vms, driver.VMInfo{Name: item.Name, Directory: item.Dir})
				}
				if !stillRegistered {
					var cleanupErr error
					if vmDir != "" && !c.dirUsedByOtherVM(vms, name, vmDir) {
						if hasProvisionArtifacts(vmDir) {
							if err := installer.SecureRemoveProvisionImage(vmDir); err != nil {
								cleanupErr = &DeleteCleanupError{Message: "VM unregistered, failed to wipe provisioning media", Err: err}
							} else {
								preWipeErr = nil
							}
						}
						if usedKeepFilesFallback && !hasRegularProvisionImage(vmDir) {
							if rmErr := removeVMDirWithRetry(ctx, vmDir); rmErr != nil {
								cleanupErr = errors.Join(cleanupErr, fmt.Errorf("remove %s: %w", vmDir, rmErr))
							}
						}
					}
					if preWipeErr != nil && cleanupErr == nil {
						cleanupErr = &DeleteCleanupError{Message: "VM unregistered, failed to wipe provisioning media before delete", Err: preWipeErr}
					}
					if usedKeepFilesFallback && vmDir == "" && cleanupErr == nil {
						cleanupErr = &DeleteCleanupError{Message: fmt.Sprintf("VM %s unregistered, could not resolve VM directory to wipe provisioning media and remove files", name)}
					}
					return wrapPostUnregisterError(errors.Join(removeErr, cleanupErr))
				}
			}
		}
		if wipedProvision {
			return fmt.Errorf("%w (provisioning media already wiped)", removeErr)
		}
		return removeErr
	}
	if vmDir == "" && usedKeepFilesFallback {
		return &DeleteCleanupError{Message: fmt.Sprintf("VM %s unregistered, could not resolve VM directory to wipe provisioning media and remove files", name)}
	}
	if vmDir != "" && (hasProvisionArtifacts(vmDir) || usedKeepFilesFallback) {
		if c.Binary == "" {
			return &DeleteCleanupError{Message: "VM unregistered, cannot verify directory exclusivity without registry or binary before wiping provisioning media"}
		}
		list, err := c.List(ctx)
		if err != nil {
			return &DeleteCleanupError{Message: "VM unregistered, failed to verify directory exclusivity before wiping provisioning media", Err: err}
		}
		vms := make([]driver.VMInfo, 0, len(list))
		for _, item := range list {
			if item.Name == name {
				return fmt.Errorf("VM %s is still registered after delete", name)
			}
			vms = append(vms, driver.VMInfo{Name: item.Name, Directory: item.Dir})
		}
		if c.dirUsedByOtherVM(vms, name, vmDir) {
			return nil
		}
		if hasProvisionArtifacts(vmDir) {
			if err := installer.SecureRemoveProvisionImage(vmDir); err != nil {
				return &DeleteCleanupError{Message: "VM unregistered, failed to wipe provisioning media", Err: err}
			}
		}
		if usedKeepFilesFallback {
			if hasRegularProvisionImage(vmDir) {
				return &DeleteCleanupError{Message: "VM unregistered, unwiped provisioning media remains"}
			}
			if rmErr := removeVMDirWithRetry(ctx, vmDir); rmErr != nil {
				return &DeleteCleanupError{Message: "VM unregistered, failed to remove VM directory", Err: rmErr}
			}
		}
		return nil
	}
	if preWipeErr != nil {
		return &DeleteCleanupError{Message: "VM unregistered, failed to wipe provisioning media before directory removal", Err: preWipeErr}
	}
	return nil
}
