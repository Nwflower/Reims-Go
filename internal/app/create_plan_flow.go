package app

import (
	"context"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

// CreatePlanRequest specifies the driver, installation source, and optional
// guest release/distro for App.GetCreatePlan.
type CreatePlanRequest struct {
	DriverID     string `json:"driver_id"`
	SourceMode   string `json:"source_mode"`
	MacOSVersion string `json:"macos_version"`
	Distro       string `json:"distro,omitempty"`
}

type createPlanDeps struct {
	inspectHost     func(dataRoot string) host.Report
	runtimeCaps     func(cfg *config.Config) (fixedModeSupported, captureSupported bool)
	existingVMNames func(ctx context.Context, cfg config.Config) []string
	lookupDriver    func(id string) (driver.Driver, bool)
}

// GetCreatePlan returns deterministic, read-only creation defaults for the
// built-in Reims macOS driver or any active driver implementing
// driver.CreatePlanProvider. It never downloads images or writes VM files.
func (a *App) GetCreatePlan(req CreatePlanRequest) (CreatePlan, error) {
	return a.getCreatePlan(req, createPlanDeps{
		inspectHost: host.Inspect,
		runtimeCaps: a.probeCreatePlanRuntimeCaps,
		existingVMNames: func(ctx context.Context, cfg config.Config) []string {
			return a.createPlanExistingVMNames(ctx, cfg)
		},
		lookupDriver: a.lookupDriverForCreatePlan,
	})
}

func (a *App) lookupDriverForCreatePlan(id string) (driver.Driver, bool) {
	a.mu.Lock()
	dr := a.driverRouter
	a.mu.Unlock()
	if dr == nil {
		return nil, false
	}
	drv, err := dr.DriverByID(id)
	if err != nil || drv == nil {
		return nil, false
	}
	return drv, true
}

func (a *App) getCreatePlan(req CreatePlanRequest, deps createPlanDeps) (CreatePlan, error) {
	cfg := a.runtimeConfig()
	loc := i18n.EffectiveLocale(cfg.Locale)

	rawDriver := strings.TrimSpace(req.DriverID)
	driverID := driver.CanonicalDriverID(rawDriver)
	if driverID == "" {
		driverID = driver.BuiltinReimsMacOSDriverID
	}

	if driverID == driver.BuiltinReimsMacOSDriverID {
		var rep host.Report
		if deps.inspectHost != nil {
			rep = deps.inspectHost(cfg.DataRoot)
		}
		var fixedMode, captureSupported bool
		if deps.runtimeCaps != nil {
			fixedMode, captureSupported = deps.runtimeCaps(&cfg)
		}
		var existing []string
		if deps.existingVMNames != nil {
			existing = deps.existingVMNames(a.baseCtx(), cfg)
		}
		return buildReimsCreatePlan(reimsCreatePlanInput{
			SourceMode:         req.SourceMode,
			MacOSVersion:       req.MacOSVersion,
			Host:               rep,
			Locale:             loc,
			ExistingNames:      existing,
			FixedModeSupported: fixedMode,
			CaptureSupported:   captureSupported,
		})
	}

	lookup := deps.lookupDriver
	if lookup == nil {
		lookup = a.lookupDriverForCreatePlan
	}
	drv, ok := lookup(driverID)
	if !ok {
		return CreatePlan{}, unsupportedCreatePlanDriverError(loc, rawDriver)
	}
	provider, ok := driver.CreatePlanProviderOf(drv)
	if !ok {
		return CreatePlan{}, unsupportedCreatePlanDriverError(loc, rawDriver)
	}

	var rep host.Report
	if deps.inspectHost != nil {
		rep = deps.inspectHost(cfg.DataRoot)
	}
	var existing []string
	if deps.existingVMNames != nil {
		existing = deps.existingVMNames(a.baseCtx(), cfg)
	}

	spec, err := provider.CreatePlan(a.baseCtx(), driver.CreatePlanInput{
		DriverID:      driverID,
		SourceMode:    req.SourceMode,
		Distro:        req.Distro,
		Host:          rep,
		Locale:        string(loc),
		ExistingNames: existing,
	})
	if err != nil {
		return CreatePlan{}, err
	}
	ready := spec.HostReady
	return CreatePlan{
		DriverID:             driverID,
		SourceMode:           spec.SourceMode,
		SupportedSourceModes: spec.SupportedSourceModes,
		RecommendedName:      spec.RecommendedName,
		CPUs:                 spec.CPUs,
		Memory:               spec.Memory,
		DiskSize:             spec.DiskSize,
		DiskController:       spec.DiskController,
		NetworkMode:          spec.NetworkMode,
		Network:              spec.Network,
		HostReady:            &ready,
		HostReadinessReason:  spec.HostReadinessReason,
		Options:              spec.Options,
	}, nil
}

func unsupportedCreatePlanDriverError(loc i18n.Locale, rawDriver string) error {
	return i18n.NewCodedError(
		loc,
		"E_CREATE_PLAN_UNSUPPORTED_DRIVER",
		"err.create_plan.unsupported_driver",
		i18n.Vars{"driver": rawDriver},
		nil,
	)
}

func (a *App) probeCreatePlanRuntimeCaps(cfg *config.Config) (fixedModeSupported, captureSupported bool) {
	if !a.dataRootUsable() || cfg == nil || strings.TrimSpace(cfg.DataRoot) == "" {
		return false, false
	}
	active, err := rt.ResolveActive(cfg)
	if err != nil || active == nil {
		return false, false
	}
	return active.Manifest.HasCapability("display-fixed-mode"), runtimeAllowsCapture(*active)
}

func (a *App) createPlanExistingVMNames(ctx context.Context, cfg config.Config) []string {
	a.mu.Lock()
	if !a.vm.lastVMsAt.IsZero() && time.Since(a.vm.lastVMsAt) <= polledMaxAge {
		names := make([]string, 0, len(a.vm.lastVMs))
		for _, vm := range a.vm.lastVMs {
			if n := strings.TrimSpace(vm.Name); n != "" {
				names = append(names, n)
			}
		}
		a.mu.Unlock()
		return names
	}
	a.mu.Unlock()

	if a.dataRootUsable() {
		if vms, err := a.polledVMs(ctx); err == nil {
			names := make([]string, 0, len(vms))
			for _, vm := range vms {
				if n := strings.TrimSpace(vm.Name); n != "" {
					names = append(names, n)
				}
			}
			return names
		}
	}
	return listRegisteredReimsVMNames(cfg.DataRoot)
}
