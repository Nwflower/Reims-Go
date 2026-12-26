package app

import (
	"errors"
	"fmt"

	vmlifecycle "github.com/Nwflower/reims-go/internal/lifecycle"
)

// Lock hierarchy for internal/app (outermost to innermost):
//
//  1. OS location/folder/runtime file locks (config.LockForMigration,
//     datamigrate.LockFolders, rt.LockRuntimeTree, rt.LockSelection)
//  2. App.selectionMu (serializes data-root switches, setup, and runtime selection)
//  3. App.configMu (serializes preference writes and data-root publication)
//  4. App.shell.pluginLifecycleMu (serializes initPlugins/shutdownPlugins/reloadPlugins)
//  5. Domain/sub-controller mutexes (sessions.mu -> confirm.mu, obs.telemetryMu,
//     obs.activityMu, display.fullscreenSyncMu, display.aspectLockSyncMu,
//     net.packetMu, vm/hostAPI/tasks/updates internal locks)
//  6. App.mu (leaf memory-only snapshot lock)
//
// Rules:
//   - Never acquire an outer lock while holding an inner lock.
//   - Never hold App.mu, configMu, selectionMu, or OS file locks across plugin
//     reloads, sidecar RPCs, control-server drains, or UI/callback notifications.

// ErrServiceUnavailable marks requests attempted while a required domain
// service is intentionally unavailable (pre-setup, read-only root, migration,
// plugin reload, shutdown, or uninitialized).
var ErrServiceUnavailable = errors.New("service unavailable")

// ServiceUnavailableError carries the structured reason why a host service is
// currently unavailable.
type ServiceUnavailableError struct {
	Service string
	Reason  string
}

func (e *ServiceUnavailableError) Error() string {
	if e == nil {
		return ErrServiceUnavailable.Error()
	}
	if e.Service == "" {
		return fmt.Sprintf("service unavailable (%s)", e.Reason)
	}
	return fmt.Sprintf("%s is unavailable (%s)", e.Service, e.Reason)
}

func (e *ServiceUnavailableError) Is(target error) bool {
	return target == ErrServiceUnavailable
}

func (a *App) requireLifecycleService() (*vmlifecycle.Service, error) {
	a.mu.Lock()
	svc := a.lifecycleSvc
	shuttingDown := a.shell.shuttingDown
	migrating := a.shell.migratingData
	needsSetup := a.needsSetup
	readOnly := a.root.ReadOnly
	reloading := a.shell.reloadDone != nil
	a.mu.Unlock()

	switch {
	case shuttingDown:
		return nil, &ServiceUnavailableError{Service: "driver lifecycle", Reason: "shutting_down"}
	case migrating:
		return nil, &ServiceUnavailableError{Service: "driver lifecycle", Reason: "migrating"}
	case needsSetup:
		return nil, &ServiceUnavailableError{Service: "driver lifecycle", Reason: "setup_required"}
	case readOnly:
		return nil, &ServiceUnavailableError{Service: "driver lifecycle", Reason: "read_only"}
	case reloading:
		return nil, &ServiceUnavailableError{Service: "driver lifecycle", Reason: "reloading"}
	case svc == nil:
		return nil, &ServiceUnavailableError{Service: "driver lifecycle", Reason: "not_initialized"}
	default:
		return svc, nil
	}
}
