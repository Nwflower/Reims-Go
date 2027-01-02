package app

import (
	"context"
	"fmt"
	"strings"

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
	drv := a.driverFor(driver.VMInfo{DriverID: id})
	return drv, drv != nil
}

func (a *App) getCreatePlan(req CreatePlanRequest, deps createPlanDeps) (CreatePlan, error) {
	cfg := a.runtimeConfig()
	loc := i18n.EffectiveLocale(cfg.Locale)

	rawDriver := strings.TrimSpace(req.DriverID)
	driverID := driver.CanonicalDriverID(rawDriver)
	if driverID == "" {
		driverID = driver.BuiltinReimsMacOSDriverID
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

	passExisting := existing
	if _, isSidecar := drv.(*driver.SidecarDriver); isSidecar {
		passExisting = nil
	}
	input := driver.CreatePlanInput{
		GuestVersion:  req.MacOSVersion,
		DriverID:      driverID,
		SourceMode:    req.SourceMode,
		Distro:        req.Distro,
		Host:          rep,
		Locale:        string(loc),
		ExistingNames: passExisting,
	}
	if deps.runtimeCaps != nil {
		input.RuntimeCaps = func() (bool, bool) { return deps.runtimeCaps(&cfg) }
	}
	spec, err := provider.CreatePlan(a.baseCtx(), input)
	if err != nil {
		return CreatePlan{}, err
	}
	recName := deduplicateRecommendedName(spec.RecommendedName, existing)
	ready := spec.HostReady
	plan := CreatePlan{
		DriverID:             driverID,
		SourceMode:           spec.SourceMode,
		SupportedSourceModes: spec.SupportedSourceModes,
		RecommendedName:      recName,
		CPUs:                 spec.CPUs,
		Memory:               spec.Memory,
		DiskSize:             spec.DiskSize,
		DiskController:       spec.DiskController,
		NetworkMode:          spec.NetworkMode,
		Network:              spec.Network,
		HostReady:            &ready,
		HostReadinessReason:  spec.HostReadinessReason,
		Options:              spec.Options,
	}
	if desktop := spec.Desktop; desktop != nil {
		// Native desktop plans predate the optional readiness fields.
		plan.DriverID, plan.HostReady = "", nil
		plan.MacOSVersion = desktop.GuestVersion
		plan.Graphics, plan.GPU = desktop.Graphics, desktop.GPU
		plan.Resolution, plan.AutoResolution = desktop.Resolution, desktop.AutoResolution
		plan.GuestLang, plan.Displays = desktop.GuestLang, desktop.Displays
		plan.Borderless, plan.Audio, plan.Logs = desktop.Borderless, desktop.Audio, desktop.Logs
		plan.SSHPort, plan.Capture = desktop.SSHPort, desktop.Capture
		if driverID == driver.BuiltinReimsMacOSDriverID && drv.RuntimeKind() == rt.FyRunKind {
			plan.DiskController = "nvme"
			_, err := macOSRuntime(&cfg)
			ready = err == nil
			plan.HostReady = &ready
			if err != nil {
				plan.HostReadinessReason = err.Error()
			}
		}
	}
	return plan, nil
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
	active, err := macOSRuntime(cfg)
	if err != nil || active == nil {
		return false, false
	}
	return active.Manifest.HasCapability("display-fixed-mode"), runtimeAllowsCapture(*active)
}

func (a *App) createPlanExistingVMNames(ctx context.Context, cfg config.Config) []string {
	a.mu.Lock()
	if a.vm.pollFresh() {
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

func deduplicateRecommendedName(base string, existing []string) string {
	name := strings.TrimSpace(base)
	if name == "" || len(existing) == 0 {
		return name
	}
	used := make(map[string]struct{}, len(existing))
	for _, n := range existing {
		if trimmed := strings.TrimSpace(n); trimmed != "" {
			used[strings.ToLower(trimmed)] = struct{}{}
		}
	}
	if _, clash := used[strings.ToLower(name)]; !clash {
		return name
	}
	for i := 2; i < 1000; i++ {
		cand := fmt.Sprintf("%s-%d", name, i)
		if _, clash := used[strings.ToLower(cand)]; !clash {
			return cand
		}
	}
	return name
}
