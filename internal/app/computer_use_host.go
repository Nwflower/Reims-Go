package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/pkg/pluginproto"
)

// computerUseHostHandlers serves the VM and console Host API. Every method is
// registered through hostMethod, which authorizes from the contract catalog in
// pkg/pluginproto and audits under the method name.
func (a *App) computerUseHostHandlers(mgr *plugin.Manager, pluginID string) map[string]plugin.RPCRequestHandler {
	if mgr == nil || mgr.Broker() == nil {
		return nil
	}
	return map[string]plugin.RPCRequestHandler{
		"host/vm.list":             a.hostAPISvc().hostVMMethod(mgr, pluginID, "host/vm.list", a.handleComputerUseVMList),
		"host/vm.get":              a.hostAPISvc().hostVMMethod(mgr, pluginID, "host/vm.get", a.handleComputerUseVMGet),
		"host/vm.telemetry":        a.hostAPISvc().hostVMMethod(mgr, pluginID, "host/vm.telemetry", a.handleComputerUseVMTelemetry),
		"host/vm.start":            a.hostAPISvc().hostVMMethod(mgr, pluginID, "host/vm.start", a.handleComputerUseVMStart),
		"host/vm.shutdown":         a.hostAPISvc().hostVMMethod(mgr, pluginID, "host/vm.shutdown", a.handleComputerUseVMShutdown),
		"host/vm.suspend":          a.hostAPISvc().hostVMMethod(mgr, pluginID, "host/vm.suspend", a.handleComputerUseVMStateChange("host/vm.suspend", a.SuspendVM)),
		"host/vm.resume":           a.hostAPISvc().hostVMMethod(mgr, pluginID, "host/vm.resume", a.handleComputerUseVMStateChange("host/vm.resume", a.ResumeVM)),
		"host/vm.restart":          a.hostAPISvc().hostVMMethod(mgr, pluginID, "host/vm.restart", a.handleComputerUseVMRestart),
		"host/vm.finishInstall":    a.hostAPISvc().hostVMMethod(mgr, pluginID, "host/vm.finishInstall", a.handleComputerUseVMFinishInstall),
		"host/vm.clone":            a.hostAPISvc().hostVMMethod(mgr, pluginID, "host/vm.clone", a.handleComputerUseVMClone),
		"host/vm.delete":           a.hostAPISvc().hostVMMethod(mgr, pluginID, "host/vm.delete", a.handleComputerUseVMDelete),
		"host/vm.snapshot.list":    a.hostAPISvc().hostVMMethod(mgr, pluginID, "host/vm.snapshot.list", a.handleComputerUseVMSnapshotList),
		"host/vm.snapshot.create":  a.hostAPISvc().hostVMMethod(mgr, pluginID, "host/vm.snapshot.create", a.handleComputerUseVMSnapshotCreate),
		"host/vm.snapshot.restore": a.hostAPISvc().hostVMMethod(mgr, pluginID, "host/vm.snapshot.restore", a.handleComputerUseVMSnapshotRestore),
		"host/console.screenshot":  a.hostAPISvc().hostVMMethod(mgr, pluginID, "host/console.screenshot", a.handleComputerUseScreenshot),
		"host/console.pointer":     a.hostAPISvc().hostVMMethod(mgr, pluginID, "host/console.pointer", a.handleComputerUsePointer),
		"host/console.key":         a.hostAPISvc().hostVMMethod(mgr, pluginID, "host/console.key", a.handleComputerUseKey),
		"host/console.type":        a.hostAPISvc().hostVMMethod(mgr, pluginID, "host/console.type", a.handleComputerUseType),
		"host/console.typeSecret":  a.hostAPISvc().hostVMMethod(mgr, pluginID, "host/console.typeSecret", a.handleComputerUseTypeSecret),
		"host/console.release":     a.hostAPISvc().hostVMMethod(mgr, pluginID, "host/console.release", a.handleComputerUseRelease),
	}
}

type computerUseVMHandler func(context.Context, json.RawMessage, *plugin.Manager, string) (any, error)

func (a *App) handleComputerUseVMList(ctx context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	if _, err := decodeHostParams[struct{}](mgr, pluginID, "host/vm.list", raw); err != nil {
		return nil, err
	}
	items, err := a.listVMsInternal(ctx)
	if err != nil {
		return nil, err
	}
	vms := make([]pluginproto.VMView, 0, len(items))
	for _, item := range items {
		info, err := a.resolveVMInfo(item.DriverID, item.Name)
		if err != nil {
			continue
		}
		vms = append(vms, a.computerUseVMView(info, mgr, pluginID))
	}
	return pluginproto.VMListResult{VMs: vms}, nil
}

func (a *App) handleComputerUseVMGet(_ context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	req, err := decodeHostParams[pluginproto.VMParams](mgr, pluginID, "host/vm.get", raw)
	if err != nil {
		return nil, err
	}
	info, err := a.resolveAuthorizedComputerUseVMInfo(mgr, pluginID, req.VM)
	if err != nil {
		return nil, err
	}
	return a.computerUseVMView(info, mgr, pluginID), nil
}

func (a *App) computerUseVMView(vm driver.VMInfo, mgr *plugin.Manager, pluginID string) pluginproto.VMView {
	accessEnabled := a.computerUseVMAccessForVM(mgr, pluginID, vm)
	view := pluginproto.VMView{
		VM:         vm.Ref().Key(),
		Name:       vm.Name,
		DriverID:   vm.DriverID,
		State:      vm.State,
		Authorized: accessEnabled,
		Phase:      computerUseVMPhase(vm),
		Owned:      a.computerUseOwned(pluginID, vm.Ref().Key()),
	}
	if vm.CPUs > 0 {
		view.CPUs = vm.CPUs
	}
	if vm.Memory != "" {
		view.Memory = vm.Memory
	}
	if vm.DiskSummary != "" {
		view.DiskSummary = vm.DiskSummary
	}
	if accessEnabled && vm.SSHPort > 0 {
		view.SSHPort = vm.SSHPort
	}
	if len(vm.Capabilities) > 0 {
		view.Capabilities = append([]string(nil), vm.Capabilities...)
	}
	if accessEnabled {
		if username := a.computerUseSSHUser(mgr, pluginID, vm); username != "" {
			view.SSHUsername = username
		}
		if len(vm.Endpoints) > 0 {
			eps := make([]pluginproto.VMEndpoint, 0, len(vm.Endpoints))
			for _, ep := range vm.Endpoints {
				eps = append(eps, pluginproto.VMEndpoint{
					Kind:   ep.Kind,
					Host:   ep.Host,
					Port:   ep.Port,
					User:   ep.User,
					Distro: ep.Distro,
					VM:     ep.VM,
					Serial: ep.Serial,
					Ready:  ep.Ready,
				})
			}
			view.Endpoints = eps
		}
	}
	return view
}

func (a *App) handleComputerUseVMStart(_ context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	req, err := decodeHostParams[pluginproto.VMParams](mgr, pluginID, "host/vm.start", raw)
	if err != nil {
		return nil, err
	}
	vm, err := a.resolveAuthorizedComputerUseVMInfo(mgr, pluginID, req.VM)
	if err != nil {
		return nil, err
	}
	if err := a.StartVM(vm.DriverID, vm.Name); err != nil {
		return nil, err
	}
	return pluginproto.OKResult{OK: true}, nil
}

func (a *App) handleComputerUseVMShutdown(_ context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	req, err := decodeHostParams[pluginproto.VMShutdownParams](mgr, pluginID, "host/vm.shutdown", raw)
	if err != nil {
		return nil, err
	}
	vm, err := a.resolveAuthorizedComputerUseVMInfo(mgr, pluginID, req.VM)
	if err != nil {
		return nil, err
	}
	if err := a.StopVM(vm.DriverID, vm.Name, req.Force); err != nil {
		return nil, err
	}
	return pluginproto.OKResult{OK: true}, nil
}

func (a *App) handleComputerUseVMStateChange(method string, change func(driverID, name string) error) computerUseVMHandler {
	return func(_ context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
		req, err := decodeHostParams[pluginproto.VMParams](mgr, pluginID, method, raw)
		if err != nil {
			return nil, err
		}
		vm, err := a.resolveAuthorizedComputerUseVMInfo(mgr, pluginID, req.VM)
		if err != nil {
			return nil, err
		}
		if err := change(vm.DriverID, vm.Name); err != nil {
			return nil, err
		}
		return pluginproto.OKResult{OK: true}, nil
	}
}

func (a *App) handleComputerUseVMRestart(ctx context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	req, err := decodeHostParams[pluginproto.VMRestartParams](mgr, pluginID, "host/vm.restart", raw)
	if err != nil {
		return nil, err
	}
	vm, err := a.resolveAuthorizedComputerUseVMInfo(mgr, pluginID, req.VM)
	if err != nil {
		return nil, err
	}
	if err := a.checkUserTakeover(vm.Ref().Key(), vm.Name); err != nil {
		return nil, err
	}
	phase, err := a.effectiveVMPhaseStrict(vm)
	if err != nil {
		return nil, err
	}
	if phase == driver.PhaseInstaller || phase == driver.PhaseRecovery {
		if err := a.authorizeProtectedPhase(ctx, mgr, pluginID, vm, phase, false, true); err != nil {
			return nil, err
		}
	}
	callCtx, cancel := a.withSessionContext(ctx, vm.Ref().Key())
	defer cancel()
	if err := callCtx.Err(); err != nil {
		return nil, err
	}
	// macOS Setup Assistant & Login Window ignore ACPI powerdown for the full
	// 90s stop_timeout_secs; cap graceful shutdown for built-in macOS restarts
	// triggered by automation so Stage 4 restarts in ~10s instead of stalling 90s.
	if vm.DriverID == driver.BuiltinReimsMacOSDriverID {
		grace := 10 * time.Second
		if req.GracefulTimeoutSec > 0 && req.GracefulTimeoutSec <= 90 {
			grace = time.Duration(req.GracefulTimeoutSec) * time.Second
		}
		release, err := a.beginVMStart()
		if err != nil {
			return nil, err
		}
		defer release()
		if _, err := a.restartMacOSVMWithGrace(callCtx, vm.Name, grace); err != nil {
			return nil, err
		}
	} else if err := a.RestartVM(vm.DriverID, vm.Name); err != nil {
		return nil, err
	}
	a.wakePoll()
	pid := int(a.rebindAgentSessionAfterRestart(vm.Ref().Key()))
	if pid == 0 {
		if polled, ok := a.polledVMForDriver(vm.DriverID, vm.Name); ok && polled.PID != nil {
			pid = *polled.PID
		}
	}
	return map[string]any{"ok": true, "vm": vm.Ref().Key(), "pid": pid}, nil
}

func (a *App) handleComputerUseVMFinishInstall(ctx context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	req, err := decodeHostParams[pluginproto.VMParams](mgr, pluginID, "host/vm.finishInstall", raw)
	if err != nil {
		return nil, err
	}
	vm, err := a.resolveAuthorizedComputerUseVMInfo(mgr, pluginID, req.VM)
	if err != nil {
		return nil, err
	}
	if err := a.checkUserTakeover(vm.Ref().Key(), vm.Name); err != nil {
		return nil, err
	}
	phase, err := a.effectiveVMPhaseStrict(vm)
	if err != nil {
		return nil, err
	}
	if phase == driver.PhaseInstaller || phase == driver.PhaseRecovery {
		if err := a.authorizeProtectedPhase(ctx, mgr, pluginID, vm, phase, false, true); err != nil {
			return nil, err
		}
	}
	callCtx, cancel := a.withSessionContext(ctx, vm.Ref().Key())
	defer cancel()
	commitGuideHandoff := a.prepareInstallGuideFinishHandoff(vm)
	livePID := 0
	if polled, ok := a.polledVMForDriver(vm.DriverID, vm.Name); ok && polled.State == "running" && polled.PID != nil && *polled.PID > 0 {
		livePID = *polled.PID
	}
	svc, release, err := a.beginVMMutation()
	if err != nil {
		return nil, err
	}
	defer release()
	var out any
	err = a.withComputerUseVM(callCtx, vm.Directory, func(opCtx context.Context) error {
		var invokeErr error
		out, invokeErr = svc.InvokeAction(opCtx, vm.Ref(), "finish_install", nil)
		return invokeErr
	})
	if err != nil {
		return nil, err
	}
	result, _ := out.(map[string]any)
	if result == nil {
		result = map[string]any{}
	}
	running, hasRunning := result["running"].(bool)
	if !hasRunning {
		running = livePID > 0
	}
	a.applyFinishInstallResult(vm.DriverID, vm.Name, result)
	commitGuideHandoff(running, livePID)
	a.markAgentSessionFinishInstallDone(vm.Ref().Key())
	result["ok"] = true
	result["vm"] = vm.Ref().Key()
	if !a.hasActiveAgentSession(vm.Ref().Key()) {
		a.markInstallGuideRecheck(vm.Name)
	}
	a.wakePoll()
	if a.hasActiveAgentSession(vm.Ref().Key()) {
		go a.refreshActiveAgentSessionAfterStart(vm.Ref().Key())
	}
	a.emitStateChangedScope("vm")
	return result, nil
}

func (a *App) handleComputerUseVMTelemetry(_ context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	req, err := decodeHostParams[pluginproto.VMParams](mgr, pluginID, "host/vm.telemetry", raw)
	if err != nil {
		return nil, err
	}
	vm, err := a.resolveAuthorizedComputerUseVMInfo(mgr, pluginID, req.VM)
	if err != nil {
		return nil, err
	}
	key := vm.Ref().Key()
	pid := 0
	state := vm.State
	if polled, ok := a.polledVMForDriver(vm.DriverID, vm.Name); ok {
		state = polled.State
		if polled.PID != nil {
			pid = *polled.PID
		}
		if vm.Directory == "" {
			vm.Directory = polled.Dir
		}
	}
	phase := a.effectiveVMPhase(vm)

	var milestones []telemetryMilestone
	var qemuErrors []string
	var diskBytes, diskDelta int64
	cpuPct := -1.0
	coldReboots := 0
	var updatedAt string

	a.obs.telemetryMu.Lock()
	if st := a.obs.vmTelemetry[key]; st != nil {
		milestones = make([]telemetryMilestone, 0, len(st.milestones))
		for _, m := range st.milestones {
			milestones = append(milestones, m)
		}
		sort.Slice(milestones, func(i, j int) bool { return milestones[i].Key < milestones[j].Key })
		qemuErrors = make([]string, 0, len(st.qemuErrors))
		for _, line := range st.qemuErrors {
			qemuErrors = append(qemuErrors, host.RedactText(line))
		}
		diskBytes = st.diskBytes
		diskDelta = st.diskDeltaBytes
		cpuPct = st.cpuPercent
		coldReboots = st.coldRebootCount
		if !st.updatedAt.IsZero() {
			updatedAt = st.updatedAt.UTC().Format(time.RFC3339)
		}
	}
	a.obs.telemetryMu.Unlock()

	if vm.Directory != "" && a.hasProvisionReadyMarker(vm.Directory) {
		hasReady := false
		for _, m := range milestones {
			if m.Key == "serial:provision_ready" {
				hasReady = true
				break
			}
		}
		if !hasReady {
			milestones = append(milestones, telemetryMilestone{Key: "serial:provision_ready", Count: 1})
			sort.Slice(milestones, func(i, j int) bool { return milestones[i].Key < milestones[j].Key })
		}
	}

	if diskBytes == 0 && vm.Directory != "" {
		diskBytes = fileSizeBytes(filepath.Join(vm.Directory, "disk.qcow2"))
	}
	return map[string]any{
		"vm":                key,
		"state":             state,
		"phase":             phase,
		"pid":               pid,
		"boot_milestones":   milestones,
		"qemu_errors":       qemuErrors,
		"disk_bytes":        diskBytes,
		"disk_delta_bytes":  diskDelta,
		"cpu_percent":       cpuPct,
		"cold_reboot_count": coldReboots,
		"updated_at":        updatedAt,
	}, nil
}

func (a *App) handleComputerUseVMClone(ctx context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	req, err := decodeHostParams[pluginproto.VMCloneParams](mgr, pluginID, "host/vm.clone", raw)
	if err != nil {
		return nil, err
	}
	cloneName := strings.TrimSpace(req.CloneName)
	if cloneName == "" {
		return nil, errors.New("clone_name is required")
	}
	vm, err := a.resolveAuthorizedComputerUseVMInfo(mgr, pluginID, req.VM)
	if err != nil {
		return nil, err
	}
	a.hostAPI.computerUseCloneMu.Lock()
	defer a.hostAPI.computerUseCloneMu.Unlock()
	if existing, listErr := recheckVMs(a, ctx); listErr != nil {
		return nil, listErr
	} else if slices.ContainsFunc(existing, func(item driver.VMListItem) bool {
		return strings.EqualFold(item.Name, cloneName) && driver.CanonicalDriverID(item.DriverID) == driver.CanonicalDriverID(vm.DriverID)
	}) {
		return nil, fmt.Errorf("VM name %q is already taken", cloneName)
	}
	// Keep ownership persistence in the same drain as the clone.
	svc, end, err := a.beginVMMutation()
	if err != nil {
		return nil, err
	}
	defer end()
	cloned, err := a.cloneVM(svc, vm.DriverID, vm.Name, cloneName)
	if err != nil {
		return nil, err
	}
	cloneRef := cloned.Ref()
	err = persistComputerUseOwnership(cloned, pluginID, cloneRef.Key(), vm.Ref().Key())
	if err != nil {
		if cleanupErr := a.DeleteVM(vm.DriverID, cloneName, false); cleanupErr != nil {
			return nil, errors.Join(err, fmt.Errorf("clean up unregistered clone %q: %w", cloneName, cleanupErr))
		}
		return nil, err
	}
	// The lifecycle service may not expose a newly-created VM until the next
	// inventory poll. Return the canonical reference immediately so callers can
	// start the clone without turning a successful clone into a false failure.
	a.markComputerUseOwnedVM(pluginID, cloneRef.Key(), true)
	return pluginproto.VMCloneResult{
		VM: cloneRef.Key(), Name: cloneName, DriverID: vm.DriverID, State: "stopped", Owned: true,
	}, nil
}

func (a *App) handleComputerUseVMDelete(ctx context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	req, err := decodeHostParams[pluginproto.VMParams](mgr, pluginID, "host/vm.delete", raw)
	if err != nil {
		return nil, err
	}
	vm, err := a.resolveComputerUseVMInfo(req.VM)
	if err != nil {
		return nil, err
	}
	// Deleting a VM is irreversible, so it stays limited to the temporary VMs
	// this plugin created. Every other VM keeps its own lifecycle.
	if !a.computerUseOwned(pluginID, vm.Ref().Key()) {
		return nil, a.computerUseHostError("not_authorized", "err.computer_use.not_owned", i18n.Vars{"name": vm.Name})
	}
	if vm.State == "running" {
		if err := a.stopVM(ctx, vm.DriverID, vm.Name, false); err != nil {
			if forceErr := a.stopVM(ctx, vm.DriverID, vm.Name, true); forceErr != nil {
				return nil, errors.Join(err, fmt.Errorf("force stop temporary VM %q: %w", vm.Name, forceErr))
			}
		}
	}
	if err := a.DeleteVM(vm.DriverID, vm.Name, false); err != nil {
		return nil, err
	}
	removeComputerUseOwnership(vm.Directory)
	a.markComputerUseOwnedVM(pluginID, vm.Ref().Key(), false)
	// The guest is gone, so nothing it held can still be held.
	a.forgetHeld(pluginID, vm.Ref().Key())
	return pluginproto.OKResult{OK: true}, nil
}

func (a *App) handleComputerUseVMSnapshotList(ctx context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	req, err := decodeHostParams[pluginproto.VMParams](mgr, pluginID, "host/vm.snapshot.list", raw)
	if err != nil {
		return nil, err
	}
	vm, err := a.resolveAuthorizedComputerUseVMInfo(mgr, pluginID, req.VM)
	if err != nil {
		return nil, err
	}
	snapshots, err := a.ListSnapshots(vm.DriverID, vm.Name)
	if err != nil {
		return nil, err
	}
	out := make([]pluginproto.Snapshot, 0, len(snapshots))
	for _, snap := range snapshots {
		out = append(out, pluginproto.Snapshot{
			ID: snap.ID, Name: snap.Name, CreatedAt: snap.CreatedAt, VMStateBytes: snap.VMStateBytes,
		})
	}
	return pluginproto.SnapshotListResult{Snapshots: out}, nil
}

func (a *App) handleComputerUseVMSnapshotCreate(_ context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	req, err := decodeHostParams[pluginproto.SnapshotNameParams](mgr, pluginID, "host/vm.snapshot.create", raw)
	if err != nil {
		return nil, err
	}
	vm, err := a.resolveAuthorizedComputerUseVMInfo(mgr, pluginID, req.VM)
	if err != nil {
		return nil, err
	}
	if err := a.CreateSnapshot(vm.DriverID, vm.Name, req.Name); err != nil {
		return nil, err
	}
	return pluginproto.SnapshotResult{OK: true, Name: strings.TrimSpace(req.Name)}, nil
}

// handleComputerUseVMSnapshotRestore restores a snapshot of any VM the user
// authorized this plugin to access. Restoring replaces the guest's state, which
// the plugin can already stop, start and clone, so it needs no separate
// consent; the call is audited like every other VM control.
func (a *App) handleComputerUseVMSnapshotRestore(_ context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	req, err := decodeHostParams[pluginproto.SnapshotNameParams](mgr, pluginID, "host/vm.snapshot.restore", raw)
	if err != nil {
		return nil, err
	}
	vm, err := a.resolveAuthorizedComputerUseVMInfo(mgr, pluginID, req.VM)
	if err != nil {
		return nil, err
	}
	if err := a.RestoreSnapshot(vm.DriverID, vm.Name, req.Name); err != nil {
		return nil, err
	}
	return pluginproto.SnapshotResult{OK: true, Name: strings.TrimSpace(req.Name)}, nil
}
