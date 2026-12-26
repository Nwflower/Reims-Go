package app

import (
	"errors"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/dataroot"
	hostsvc "github.com/Nwflower/reims-go/internal/service/host"
)

// hostInspector collects the host part of a state request.
type hostInspector func(*config.Config, dataroot.Status) hostsvc.DoctorSnapshot

func (a *App) inspectHost(cfg *config.Config, root dataroot.Status) hostsvc.DoctorSnapshot {
	return hostsvc.InspectDoctor(a.baseCtx(), cfg, root, a.nativeVirtualizationStatus)
}

// RefreshHost invalidates the runner result before the next state request.
func (a *App) RefreshHost() { a.shell.appleVZProbe.Invalidate(false) }

// GetStartupState is GetState for the first paint: it skips the slow host
// probes and marks its report as probing. The window replaces it with GetState.
func (a *App) GetStartupState() AppState {
	a.shell.startup.WaitRoot() // a read-only folder must not flash the workspace
	return a.stateWith(hostsvc.InspectDoctorStartup)
}

// driversStarting reports whether a VM listing failed only because startup has
// not published the drivers yet.
func (a *App) driversStarting(err error) bool {
	var unavailable *ServiceUnavailableError
	return errors.As(err, &unavailable) && unavailable.Reason == "not_initialized" && a.shell.startup.Starting()
}
