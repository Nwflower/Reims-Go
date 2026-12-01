package guest

import (
	"context"

	"github.com/Nwflower/reims-go/internal/macos/installguide"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
)

// LegacyInstallGuideID was the standalone plugin merged into the macOS guest.
const LegacyInstallGuideID = "builtin.install-guide"

// ServiceInstallGuide remains stable for host and third-party consumers.
const ServiceInstallGuide = "ui.install-guide"

func activateInstallGuide(_ context.Context, sc *plugin.Scope, cb builtin.HostCallbacks) {
	mgr := installguide.NewManager(cb.OnInstallGuidesChanged)
	sc.Provide(ServiceInstallGuide, "1.0.0", mgr)
	sc.OnDispose(mgr.Close)

	hooks := sc.Registry().Hooks()
	cancelVM := func(_ context.Context, raw any) (any, error) {
		if ev, ok := raw.(plugin.VMEventPayload); ok && ev.VMName != "" {
			mgr.Cancel(ev.VMName)
		}
		return nil, nil
	}
	hooks.Subscribe(sc, plugin.HookRegistration{Event: plugin.EventVMAfterStop, Builtin: true, Handler: cancelVM})
	hooks.Subscribe(sc, plugin.HookRegistration{Event: plugin.EventVMDeleted, Builtin: true, Handler: cancelVM})
	if cb.SyncInstallGuides != nil {
		cb.SyncInstallGuides()
	}
}
