// Package vm provides shared driver-routed VM workflows used by both the
// desktop GUI and the CLI without duplicating internal/lifecycle.
package vm

import (
	"context"
	"errors"
	"io"
	"strings"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/lifecycle"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

// CreateOptions configures driver-routed VM creation through CreateWithDriver.
type CreateOptions struct {
	Stdout io.Writer
	Stderr io.Writer
	// RunCreate overrides the default drv.Create call (for example, desktop
	// task-tracked Apple restore creation) while keeping hook/validation parity.
	RunCreate func(ctx context.Context, drv driver.Driver, req driver.CreateRequest) error
	// Start starts the newly created VM via lifecycle after EventVMAfterCreate.
	Start bool
}

// CreateWithDriver resolves the target driver, runs plugin BeforeCreate hooks
// and option patches (without overriding explicit request options), validates
// the request, creates the VM, emits EventVMAfterCreate, and optionally starts
// the VM.
func CreateWithDriver(
	ctx context.Context,
	reg *plugin.Registry,
	router *driver.Router,
	lc *lifecycle.Service,
	req driver.CreateRequest,
	opts CreateOptions,
) (driver.Driver, error) {
	if router == nil {
		return nil, errors.New("driver router not initialized")
	}
	drv, err := router.DriverByID(req.DriverID)
	if err != nil {
		return nil, err
	}
	req.DriverID = drv.ID()
	if reg != nil {
		res := reg.Hooks().DispatchBeforeCreate(ctx, plugin.BeforeCreatePayload{
			VMName:   req.Name,
			DriverID: drv.ID(),
			Options:  req.Options,
		})
		if len(res.Errors) > 0 {
			return nil, errors.New(res.Errors[0])
		}
		if len(res.Patches) > 0 {
			if req.Options == nil {
				req.Options = map[string]any{}
			}
			for k, v := range res.Patches {
				if _, exists := req.Options[k]; !exists {
					req.Options[k] = v
				}
			}
		}
	}
	if issues := drv.ValidateCreate(ctx, req); len(issues) > 0 {
		return nil, errors.New(issues[0].Message)
	}
	if opts.RunCreate != nil {
		if err := opts.RunCreate(ctx, drv, req); err != nil {
			return nil, err
		}
	} else if err := drv.Create(ctx, req, opts.Stdout, opts.Stderr); err != nil {
		return nil, err
	}
	if reg != nil {
		reg.Hooks().DispatchObserve(plugin.EventVMAfterCreate, plugin.VMEventPayload{
			VMName:   req.Name,
			DriverID: drv.ID(),
		})
	}
	if opts.Start && lc != nil {
		if _, err := lc.Start(ctx, driver.NewVMRef(drv.ID(), req.Name), opts.Stdout, opts.Stderr); err != nil {
			return drv, err
		}
	}
	return drv, nil
}

// ColdRebootQMPAddrs extracts non-empty qmp_addr values from post-start cold
// reboot watcher actions returned by a driver.
func ColdRebootQMPAddrs(res driver.StartResult) []string {
	var addrs []string
	for _, action := range res.PostStart {
		if action.Kind != "qmp.watch_cold_reboot" {
			continue
		}
		if addr, _ := action.Params["qmp_addr"].(string); addr != "" {
			addrs = append(addrs, addr)
		}
	}
	return addrs
}

// ValidateSnapshotName trims and validates a restore point name with localized
// coded errors.
func ValidateSnapshotName(loc i18n.Locale, raw string) (string, error) {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		return "", i18n.NewCodedError(loc, "E_SNAPSHOT_NAME_EMPTY", "err.snapshot.name_empty", nil, nil)
	}
	if len([]rune(clean)) > 64 {
		return "", i18n.NewCodedError(loc, "E_SNAPSHOT_NAME_TOO_LONG", "err.snapshot.name_too_long", nil, nil)
	}
	if _, err := driver.ValidateSnapshotName(clean); err != nil {
		return "", i18n.NewCodedError(loc, "E_SNAPSHOT_NAME_INVALID", "err.snapshot.name_invalid", nil, err)
	}
	return clean, nil
}

// ApplyResumedAffinity inspects the resumed VM's live PID and applies P-core
// affinity policy when running, returning any informational log line.
func ApplyResumedAffinity(ctx context.Context, lc *lifecycle.Service, cfg *config.Config, rep host.Report, ref driver.VMRef, vm driver.VMInfo) string {
	if lc == nil || cfg == nil {
		return ""
	}
	list, err := lc.List(ctx)
	if err != nil {
		return ""
	}
	for _, item := range list {
		if item.Ref() != ref || item.State != "running" || item.PID == nil || *item.PID <= 0 {
			continue
		}
		vmDir := item.Directory
		if vmDir == "" {
			vmDir = vm.Directory
		}
		if line, _ := vmstart.ApplyVMAffinity(cfg.Locale, rep, vmDir, cfg.AutoPinPCores, *item.PID, vm.CPUs, false); line != "" {
			return line
		}
	}
	return ""
}

// SuspendProgressPercent normalizes mapped-ram and conventional driver progress.
func SuspendProgressPercent(p driver.SuspendProgress) (int, bool) {
	if p.Status == "completed" {
		return 100, true
	}
	if p.Total <= 0 {
		return 0, false
	}
	// With mapped-ram, zero pages are skipped so Transferred stays below Total;
	// Total - Remaining tracks actual scan/save completion across all RAM.
	done := p.Total - p.Remaining
	if done < 0 {
		done = 0
	}
	if done > p.Total {
		done = p.Total
	}
	pct := int(done * 100 / p.Total)
	if pct >= 100 {
		pct = 99
	}
	return pct, true
}
