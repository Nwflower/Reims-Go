package cli

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver/reims"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

func suspendVM(ctx context.Context, _ *config.Config, prep *vmstart.Prep, name string) error {
	d, release, err := vmstart.LockVM(ctx, prep.Client, name)
	if err != nil {
		return err
	}
	defer release()

	fmt.Fprintf(os.Stderr, "Suspending %s to %s...\n", name, reims.SuspendStateFileName)
	info, err := prep.SuspendSnapshot(ctx, d, nil)
	if err != nil {
		return err
	}
	fmt.Printf("Suspended %s (%.2f GiB saved)\n", name, float64(info.VMStateSize)/float64(1<<30))
	return nil
}

func resumeVM(ctx context.Context, cfg *config.Config, prep *vmstart.Prep, name string) error {
	d, release, err := vmstart.LockVM(ctx, prep.Client, name)
	if err != nil {
		return err
	}
	defer release()
	return resumeLocked(ctx, cfg, prep, d, host.Inspect(cfg.DataRoot))
}

func resumeLocked(ctx context.Context, cfg *config.Config, prep *vmstart.Prep, d reims.VMDetail, rep host.Report) error {
	fmt.Fprintf(os.Stderr, "Resuming %s from %s...\n", d.Name, reims.SuspendStateFileName)
	startAt := time.Now()
	if err := prep.ResumeSnapshot(ctx, d, rep, os.Stdout, os.Stderr); err != nil {
		return err
	}
	if vms, err := prep.Client.List(ctx); err == nil {
		for _, vm := range vms {
			if vm.Name != d.Name || vm.State != "running" || vm.PID == nil || *vm.PID <= 0 {
				continue
			}
			if line, _ := vmstart.ApplyVMAffinity(cfg.Locale, rep, d.Directory, cfg.AutoPinPCores, *vm.PID, d.CPUs, false); line != "" {
				fmt.Fprintln(os.Stderr, line)
			}
		}
	}
	fmt.Printf("Resumed %s in %.1fs\n", d.Name, time.Since(startAt).Seconds())
	return nil
}

func discardSuspendVM(ctx context.Context, cfg *config.Config, prep *vmstart.Prep, name string) error {
	d, release, err := vmstart.LockVM(ctx, prep.Client, name)
	if err != nil {
		return err
	}
	defer release()
	if err := vmstart.DiscardSnapshot(cfg.Locale, d); err != nil {
		return err
	}
	fmt.Printf("Discarded suspend state for %s\n", name)
	return nil
}
