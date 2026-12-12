package app

import (
	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/dataroot"
	hostsvc "github.com/Nwflower/reims-go/internal/service/host"
)

func (a *App) inspectHost(cfg *config.Config, root dataroot.Status) hostsvc.DoctorSnapshot {
	return hostsvc.InspectDoctor(a.baseCtx(), cfg, root, a.nativeVirtualizationStatus)
}

// RefreshHost invalidates the runner result before the next state request.
func (a *App) RefreshHost() { a.shell.appleVZProbe.Invalidate(false) }
