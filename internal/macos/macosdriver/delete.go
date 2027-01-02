package macosdriver

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/macos/registry"
	"github.com/Nwflower/reims-go/internal/macos/reims"
)

const vmOperationLockFile = ".reims-go-vm-operation.lock"

func (d *ReimsMacOSDriver) deleteFyRun(ctx context.Context, name string, keep bool) error {
	var dir string
	var releaseVM, releaseDisk func()
	defer func() {
		if releaseDisk != nil {
			releaseDisk()
		}
		if releaseVM != nil {
			releaseVM()
		}
	}()
	err := d.store().UpdateRegistry(ctx, func(reg *registry.Registry) error {
		for i, e := range reg.VMs {
			if e.Name != name {
				continue
			}
			dir = e.Dir
			if !filepath.IsAbs(dir) || filepath.Dir(dir) == dir {
				return errors.New("unsafe VM directory")
			}
			var err error
			releaseVM, err = reims.LockVMDirectory(dir)
			if err != nil {
				return err
			}
			if err = d.checkFyMutable(dir, name); err != nil {
				return err
			}
			if !keep {
				if driver.ReadOwnerDriver(dir) != d.ID() {
					return errors.New("cannot remove unowned VM files; unregister with keep-files instead")
				}
				cfg := d.getConfig()
				for _, other := range reg.VMs {
					if other.Name != name && insideVMDir(dir, other.Dir) {
						return fmt.Errorf("VM directory contains %s", other.Name)
					}
				}
				if insideVMDir(dir, cfg.DataRoot) {
					return errors.New("refusing to delete data root")
				}
				det, _, err := d.fyDetail(name, dir)
				if err != nil {
					return err
				}
				releaseDisk, err = d.lockFyDisk(ctx, det)
				if err != nil {
					return err
				}
			}
			reg.VMs = slices.Delete(reg.VMs, i, i+1)
			return nil
		}
		return os.ErrNotExist
	})
	if err != nil || keep {
		return err
	}
	vmUnlock := releaseVM
	releaseVM = nil
	return removeLockedVMDir(dir, vmUnlock)
}

// removeLockedVMDir deletes all VM files while the caller still holds the
// directory lock (so no concurrent operation can start or mutate the VM),
// releases the lock handle so Windows permits removing the lock file itself,
// and finishes with a non-recursive empty-directory remove.
func removeLockedVMDir(dir string, releaseVM func()) error {
	released := false
	unlock := func() {
		if !released && releaseVM != nil {
			released = true
			releaseVM()
		}
	}
	defer unlock()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		if entry.Name() == vmOperationLockFile {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, entry.Name())); err != nil {
			return err
		}
	}
	unlock()
	if err := os.Remove(filepath.Join(dir, vmOperationLockFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Remove(dir); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func insideVMDir(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && filepath.IsLocal(rel)
}
