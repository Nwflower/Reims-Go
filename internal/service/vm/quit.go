package vm

import (
	"context"
	"errors"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
)

const QuitVMTimeout = 10 * time.Second

func StopListedVMs(ctx context.Context, loc i18n.Locale, list func(context.Context) ([]driver.VMListItem, error), stop func(context.Context, driver.VMListItem) error) error {
	stopped := make(map[string]bool)
	for {
		listCtx, cancel := context.WithTimeout(ctx, QuitVMTimeout)
		vms, err := list(listCtx)
		cancel()
		if err != nil {
			return err
		}
		var next *driver.VMListItem
		for i := range vms {
			vm := vms[i]
			if vm.State == "running" {
				key := driver.NewVMRef(vm.DriverID, vm.Name).Key()
				if stopped[key] {
					return errors.New(i18n.M(loc, "err.quit.stop_failed", i18n.Vars{"name": vm.Name}))
				}
				if next == nil {
					cp := vm
					next = &cp
				}
			}
		}
		if next == nil {
			return nil
		}
		stopCtx, cancel := context.WithTimeout(ctx, QuitVMTimeout)
		err = stop(stopCtx, *next)
		ctxErr := stopCtx.Err()
		cancel()
		if errors.Is(ctxErr, context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
			return errors.New(i18n.M(loc, "err.quit.timeout", i18n.Vars{"name": next.Name}))
		}
		if err != nil {
			return errors.New(i18n.M(loc, "err.quit.stop_failed", i18n.Vars{"name": next.Name}))
		}
		stopped[driver.NewVMRef(next.DriverID, next.Name).Key()] = true
	}
}
