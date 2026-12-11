package reims

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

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

func (c *Client) deleteKeepFilesWithCoW(ctx context.Context, name string, removeVM func() error) error {
	if c.imagesDir != "" || c.registryDir != "" {
		registry, err := c.lockDeleteRegistry(ctx)
		if err != nil {
			return err
		}
		defer registry()
	}
	var vmDir string
	if c.registryDir != "" {
		if beforeVMs, err := readRegisteredVMs(c.registryDir); err == nil {
			vmDir = findRegisteredVM(beforeVMs, name).Directory
		}
	}
	if err := removeVM(); err != nil {
		return err
	}
	if vmDir == "" || c.registryDir == "" {
		return nil
	}
	afterVMs, err := readRegisteredVMs(c.registryDir)
	if err != nil {
		return &DeleteCleanupError{Message: "VM unregistered, failed to re-read registry before wiping provisioning media", Err: err}
	}
	if findRegisteredVM(afterVMs, name).Directory != "" {
		return nil
	}
	if c.dirUsedByOtherVM(afterVMs, name, vmDir) {
		return nil
	}
	if !hasProvisionArtifacts(vmDir) {
		return nil
	}
	if err := installer.SecureRemoveProvisionImage(vmDir); err != nil {
		return &DeleteCleanupError{Message: "VM unregistered, failed to wipe provisioning media", Err: err}
	}
	return nil
}

func (c *Client) wipeProvisionBeforeFullDelete(vmDir string) (bool, error) {
	if !hasProvisionArtifacts(vmDir) {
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

// DeleteUnchecked runs deleteWithCoW when invoked from Driver.Delete even when
// imagesDir and registryDir are both empty; in that case no registry guards apply.
func (c *Client) deleteFullWithoutRegistry(removeVM func() error) error {
	return removeVM()
}

var _ io.Writer = io.Discard
