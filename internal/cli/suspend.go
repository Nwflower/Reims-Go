package cli

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	vmsvc "github.com/Nwflower/reims-go/internal/service/vm"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

func suspendVM(ctx context.Context, cfg *config.Config, driverID, name string) error {
	svc, closeService, err := openCLILifecycle(cfg)
	if err != nil {
		return err
	}
	defer closeService()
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

func resumeVM(ctx context.Context, cfg *config.Config, driverID, name string, viaWindow, headless bool) error {
	svc, closeService, err := openCLILifecycle(cfg)
	if err != nil {
		return err
	}
	defer closeService()
	_, vm, err := svc.Resolve(ctx, driverID, name)
	if err != nil {
		return err
	}
	ref := vm.Ref()
	if viaWindow && windowHandoffWorks {
		return runInWindow(ctx, cfg, ref.DriverID, ref.Name, true, headless)
	}
	if err := requireDirectNetwork(vm); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "Resuming %s...\n", ref.Name)
	startAt := time.Now()
	resumeCtx := ctx
	if headless {
		resumeCtx = vmstart.WithHeadless(resumeCtx)
	}
	if _, err := svc.Resume(resumeCtx, ref, nil, os.Stdout, os.Stderr); err != nil {
		return err
	}
	rep := host.Inspect(cfg.DataRoot)
	if line := vmsvc.ApplyResumedAffinity(ctx, svc, cfg, rep, ref, vm); line != "" {
		fmt.Fprintln(os.Stderr, line)
	}
	fmt.Printf("Resumed %s in %.1fs\n", ref.Name, time.Since(startAt).Seconds())
	return nil
}

func discardSuspendVM(ctx context.Context, cfg *config.Config, driverID, name string) error {
	svc, closeService, err := openCLILifecycle(cfg)
	if err != nil {
		return err
	}
	defer closeService()
	if err := svc.DiscardSuspend(ctx, driver.VMRef{DriverID: driverID, Name: name}); err != nil {
		return err
	}
	fmt.Printf("Discarded suspend state for %s\n", name)
	return nil
}
