package cli

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/lifecycle"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

func suspendVM(ctx context.Context, cfg *config.Config, driverID, name string) error {
	mgr, router, err := openCLIPluginManager(cfg, false)
	if err != nil {
		return err
	}
	defer mgr.Close()
	svc := lifecycle.New(mgr.Registry(), router, nil)
	_, vm, err := svc.Resolve(ctx, driverID, name)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "Suspending %s...\n", vm.Name)
	res, err := svc.Suspend(ctx, vm.Ref(), nil, os.Stdout, os.Stderr)
	if err != nil {
		return err
	}
	fmt.Printf("Suspended %s (%.2f GiB saved)\n", vm.Name, float64(res.VMStateSize)/float64(1<<30))
	return nil
}

func resumeVM(ctx context.Context, cfg *config.Config, driverID, name string) error {
	mgr, router, err := openCLIPluginManager(cfg, false)
	if err != nil {
		return err
	}
	defer mgr.Close()
	svc := lifecycle.New(mgr.Registry(), router, nil)
	_, vm, err := svc.Resolve(ctx, driverID, name)
	if err != nil {
		return err
	}
	ref := vm.Ref()
	fmt.Fprintf(os.Stderr, "Resuming %s...\n", ref.Name)
	startAt := time.Now()
	if _, err := svc.Resume(ctx, ref, nil, os.Stdout, os.Stderr); err != nil {
		return err
	}
	rep := host.Inspect(cfg.DataRoot)
	if list, err := svc.List(ctx); err == nil {
		for _, item := range list {
			if item.Ref() != ref || item.State != "running" || item.PID == nil || *item.PID <= 0 {
				continue
			}
			vmDir := item.Directory
			if vmDir == "" {
				vmDir = vm.Directory
			}
			if line, _ := vmstart.ApplyVMAffinity(cfg.Locale, rep, vmDir, cfg.AutoPinPCores, *item.PID, vm.CPUs, false); line != "" {
				fmt.Fprintln(os.Stderr, line)
			}
		}
	}
	fmt.Printf("Resumed %s in %.1fs\n", ref.Name, time.Since(startAt).Seconds())
	return nil
}

func discardSuspendVM(ctx context.Context, cfg *config.Config, driverID, name string) error {
	mgr, router, err := openCLIPluginManager(cfg, false)
	if err != nil {
		return err
	}
	defer mgr.Close()
	svc := lifecycle.New(mgr.Registry(), router, nil)
	if err := svc.DiscardSuspend(ctx, driver.VMRef{DriverID: driverID, Name: name}); err != nil {
		return err
	}
	fmt.Printf("Discarded suspend state for %s\n", name)
	return nil
}
