package vm

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
)

const QuitVMTimeout = 10 * time.Second

// AcquireMutation holds the location stable until the cross-process lease
// is released. Both acquisition and rollback may perform filesystem I/O.
func AcquireMutation(root string, loc i18n.Locale, admit func(string, string) (func(), error)) (func(), error) {
	unlock, err := config.LockForUse(loc)
	if err != nil || admit == nil {
		return unlock, err
	}
	leave, err := admit(root, "desktop")
	if err != nil {
		unlock()
		return nil, err
	}
	return func() { leave(); unlock() }, nil
}

func StopListedVMs(ctx context.Context, loc i18n.Locale, list func(context.Context) ([]driver.VMListItem, error), stop func(context.Context, driver.VMListItem) error) error {
	stopped := make(map[string]bool)
	for {
		listCtx, cancel := context.WithTimeout(ctx, QuitVMTimeout)
		vms, err := list(listCtx)
		if err == nil {
			err = listCtx.Err()
		}
		cancel()
		if err != nil {
			return err
		}
		var batch []driver.VMListItem
		for _, vm := range vms {
			if vm.State != "running" {
				continue
			}
			key := driver.NewVMRef(vm.DriverID, vm.Name).Key()
			if stopped[key] {
				return errors.New(i18n.M(loc, "err.quit.stop_failed", i18n.Vars{"name": vm.Name}))
			}
			batch = append(batch, vm)
		}
		if len(batch) == 0 {
			return nil
		}
		for _, vm := range batch {
			if err := ctx.Err(); err != nil {
				return err
			}
			stopCtx, cancel := context.WithTimeout(ctx, QuitVMTimeout)
			err = stop(stopCtx, vm)
			ctxErr := stopCtx.Err()
			cancel()
			if errors.Is(ctxErr, context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
				return errors.New(i18n.M(loc, "err.quit.timeout", i18n.Vars{"name": vm.Name}))
			}
			if ctxErr != nil {
				return ctxErr
			}
			if err != nil && !errors.Is(err, driver.ErrVMNotRunning) && !errors.Is(err, os.ErrNotExist) {
				return errors.New(i18n.M(loc, "err.quit.stop_failed", i18n.Vars{"name": vm.Name}))
			}
			stopped[driver.NewVMRef(vm.DriverID, vm.Name).Key()] = true
		}
	}
}
