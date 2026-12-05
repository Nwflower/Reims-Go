package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/thumb"
)

const computerUsePreviewWidth = 1280
const computerUseMaxTextRunes = 4000
const computerUseSecretPluginID = "reims.agent"

const computerUseOwnershipFile = ".reims-go-computer-use"
const computerUseCloneRequestPrefix = "__agent-"
const computerUseCloneNamePrefix = "reims-agent-"

func isComputerUseCloneName(name string) bool {
	return strings.HasPrefix(name, computerUseCloneNamePrefix) || strings.HasPrefix(name, computerUseCloneRequestPrefix)
}

type computerUseOwnership struct {
	Version  int    `json:"version"`
	PluginID string `json:"plugin_id"`
	VMKey    string `json:"vm_key"`
}

func (a *App) computerUseHostHandlers(mgr *plugin.Manager, pluginID string) map[string]plugin.RPCRequestHandler {
	if mgr == nil || mgr.Broker() == nil {
		return nil
	}
	handlers := map[string]plugin.RPCRequestHandler{
		"host/vm.list":             a.authorizedComputerUseVMHandler(mgr, pluginID, "vm:read", "host/vm.list", a.handleComputerUseVMList),
		"host/vm.get":              a.authorizedComputerUseVMHandler(mgr, pluginID, "vm:read", "host/vm.get", a.handleComputerUseVMGet),
		"host/vm.telemetry":        a.authorizedComputerUseVMHandler(mgr, pluginID, "vm:read", "host/vm.telemetry", a.handleComputerUseVMTelemetry),
		"host/vm.start":            a.authorizedComputerUseVMHandler(mgr, pluginID, "vm:control", "host/vm.start", a.handleComputerUseVMStart),
		"host/vm.shutdown":         a.authorizedComputerUseVMHandler(mgr, pluginID, "vm:control", "host/vm.shutdown", a.handleComputerUseVMShutdown),
		"host/vm.suspend":          a.authorizedComputerUseVMHandler(mgr, pluginID, "vm:control", "host/vm.suspend", a.handleComputerUseVMStateChange(a.SuspendVMWithDriver)),
		"host/vm.resume":           a.authorizedComputerUseVMHandler(mgr, pluginID, "vm:control", "host/vm.resume", a.handleComputerUseVMStateChange(a.ResumeVMWithDriver)),
		"host/vm.restart":          a.authorizedComputerUseVMHandler(mgr, pluginID, "vm:control", "host/vm.restart", a.handleComputerUseVMRestart),
		"host/vm.finishInstall":    a.authorizedComputerUseVMHandler(mgr, pluginID, "vm:control", "host/vm.finishInstall", a.handleComputerUseVMFinishInstall),
		"host/vm.clone":            a.authorizedComputerUseVMHandler(mgr, pluginID, "vm:control", "host/vm.clone", a.handleComputerUseVMClone),
		"host/vm.delete":           a.authorizedComputerUseVMHandler(mgr, pluginID, "vm:control", "host/vm.delete", a.handleComputerUseVMDelete),
		"host/vm.snapshot.list":    a.authorizedComputerUseVMHandler(mgr, pluginID, "vm:control", "host/vm.snapshot.list", a.handleComputerUseVMSnapshotList),
		"host/vm.snapshot.create":  a.authorizedComputerUseVMHandler(mgr, pluginID, "vm:control", "host/vm.snapshot.create", a.handleComputerUseVMSnapshotCreate),
		"host/vm.snapshot.restore": a.authorizedComputerUseVMHandler(mgr, pluginID, "vm:control", "host/vm.snapshot.restore", a.handleComputerUseVMSnapshotRestore),
		"host/console.screenshot":  a.authorizedComputerUseVMHandler(mgr, pluginID, "vm:screen", "host/console.screenshot", a.handleComputerUseScreenshot),
		"host/console.pointer":     a.authorizedComputerUseVMHandler(mgr, pluginID, "qmp:write", "host/console.pointer", a.handleComputerUsePointer),
		"host/console.key":         a.authorizedComputerUseVMHandler(mgr, pluginID, "qmp:write", "host/console.key", a.handleComputerUseKey),
		"host/console.type":        a.authorizedComputerUseVMHandler(mgr, pluginID, "qmp:write", "host/console.type", a.handleComputerUseType),
	}
	// The plugin ID is supplied by the manager while wiring the sidecar, never
	// by the channel payload. Keep the handler registered for a stable method
	// table, then enforce trust (official or dev-linked) + per-VM authorization.
	handlers["host/console.typeSecret"] = a.authorizedComputerUseVMHandler(mgr, pluginID, "qmp:write", "host/console.typeSecret", a.handleComputerUseTypeSecret)
	return handlers
}

type computerUseVMHandler func(context.Context, json.RawMessage, *plugin.Manager, string) (any, error)

func (a *App) authorizedComputerUseVMHandler(mgr *plugin.Manager, pluginID, permission, method string, run computerUseVMHandler) plugin.RPCRequestHandler {
	return a.authorizedComputerUseHandler(mgr, pluginID, permission, method, func(ctx context.Context, raw json.RawMessage) (any, error) {
		return run(ctx, raw, mgr, pluginID)
	})
}

func (a *App) isTrustedSecretTypingPlugin(mgr *plugin.Manager, pluginID string) bool {
	if pluginID == computerUseSecretPluginID {
		return true
	}
	if mgr == nil || mgr.Registry() == nil {
		return false
	}
	info, ok := mgr.Registry().Info(pluginID)
	if !ok {
		return false
	}
	return info.Trust == plugin.TrustOfficial || info.Trust == plugin.TrustDev
}

func (a *App) handleComputerUseTypeSecret(ctx context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	if !a.isTrustedSecretTypingPlugin(mgr, pluginID) {
		return nil, errors.New("secret typing requires an official or dev-linked plugin")
	}
	var req struct {
		VM      string `json:"vm"`
		Setting string `json:"setting"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	settingName := strings.TrimSpace(req.Setting)
	if settingName == "" {
		return nil, errors.New("secret setting name is required")
	}
	vm, route, err := a.resolveComputerUseVM(ctx, mgr, pluginID, req.VM, true)
	if err != nil {
		return nil, err
	}
	if mgr == nil {
		return nil, errors.New("plugin manager is unavailable")
	}
	secret, err := mgr.SecretSetting(pluginID, vm.Ref().Key(), settingName)
	if err != nil {
		return nil, err
	}
	defer func() { secret = "" }()
	runeCount := utf8.RuneCountInString(secret)
	if len(secret) == 0 || runeCount > computerUseMaxTextRunes {
		return nil, errors.New("secret must contain between 1 and 4000 characters")
	}
	callCtx, cancelCall := a.withSessionContext(ctx, vm.Ref().Key())
	defer cancelCall()
	var count int
	if route.kind == consoleRouteDriver {
		count, err = route.console.ConsoleType(callCtx, vm.Name, secret)
	} else {
		service, svcErr := a.computerUseService()
		if svcErr != nil {
			return nil, svcErr
		}
		count, err = service.TypeText(callCtx, vm.Directory, secret, nil)
	}
	if err != nil {
		return nil, err
	}
	if mgr.Broker() != nil {
		mgr.Broker().Audit(pluginID, "TYPE_SECRET", fmt.Sprintf("setting=%s len=%d", settingName, runeCount))
	}
	return map[string]any{"characters": count}, nil
}

func (a *App) handleComputerUseVMList(ctx context.Context, _ json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	items, err := a.listVMsInternal(ctx)
	if err != nil {
		return nil, err
	}
	vms := make([]map[string]any, 0, len(items))
	for _, item := range items {
		info, err := a.resolveVMInfo(item.DriverID, item.Name)
		if err != nil {
			continue
		}
		vms = append(vms, a.computerUseVMView(info, mgr, pluginID))
	}
	return map[string]any{"vms": vms}, nil
}

func (a *App) handleComputerUseVMGet(_ context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	var req struct {
		VM string `json:"vm"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	info, err := a.resolveAuthorizedComputerUseVMInfo(mgr, pluginID, req.VM)
	if err != nil {
		return nil, err
	}
	return a.computerUseVMView(info, mgr, pluginID), nil
}

func (a *App) computerUseVMView(vm driver.VMInfo, mgr *plugin.Manager, pluginID string) map[string]any {
	accessEnabled := a.computerUseVMAccessEnabled(mgr, pluginID, vm.Ref().Key())
	view := map[string]any{
		"vm":         vm.Ref().Key(),
		"name":       vm.Name,
		"driver_id":  vm.DriverID,
		"state":      vm.State,
		"authorized": accessEnabled,
		"phase":      computerUseVMPhase(vm),
		"owned":      a.computerUseOwned(pluginID, vm.Ref().Key()),
	}
	if vm.CPUs > 0 {
		view["cpus"] = vm.CPUs
	}
	if vm.Memory != "" {
		view["memory"] = vm.Memory
	}
	if vm.DiskSummary != "" {
		view["disk_summary"] = vm.DiskSummary
	}
	if accessEnabled && vm.SSHPort > 0 {
		view["ssh_port"] = vm.SSHPort
	}
	if len(vm.Capabilities) > 0 {
		view["capabilities"] = append([]string(nil), vm.Capabilities...)
	}
	if accessEnabled {
		username := a.GetVMSSHUserWithDriver(vm.DriverID, vm.Name)
		if mgr != nil {
			settings := mgr.GetSettings(pluginID, vm.Ref().Key(), false)
			if configured, ok := settings["username"].(string); ok && strings.TrimSpace(configured) != "" {
				username = strings.TrimSpace(configured)
			}
		}
		if username != "" {
			view["ssh_username"] = username
		}
	}
	return view
}

func (a *App) handleComputerUseVMStart(_ context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	var req struct {
		VM string `json:"vm"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	vm, err := a.resolveAuthorizedComputerUseVMInfo(mgr, pluginID, req.VM)
	if err != nil {
		return nil, err
	}
	if err := a.StartVMWithDriver(vm.DriverID, vm.Name); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

func (a *App) handleComputerUseVMShutdown(_ context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	var req struct {
		VM string `json:"vm"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	vm, err := a.resolveAuthorizedComputerUseVMInfo(mgr, pluginID, req.VM)
	if err != nil {
		return nil, err
	}
	if err := a.StopVMWithDriver(vm.DriverID, vm.Name, false); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

func (a *App) handleComputerUseVMStateChange(change func(driverID, name string) error) computerUseVMHandler {
	return func(_ context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
		var req struct {
			VM string `json:"vm"`
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		vm, err := a.resolveAuthorizedComputerUseVMInfo(mgr, pluginID, req.VM)
		if err != nil {
			return nil, err
		}
		if err := change(vm.DriverID, vm.Name); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil
	}
}

func (a *App) handleComputerUseVMRestart(ctx context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	var req struct {
		VM                 string `json:"vm"`
		GracefulTimeoutSec int    `json:"graceful_timeout_sec,omitempty"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	vm, err := a.resolveAuthorizedComputerUseVMInfo(mgr, pluginID, req.VM)
	if err != nil {
		return nil, err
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
		if err := a.beginVMStart(); err != nil {
			return nil, err
		}
		defer a.vmStarts.Done()
		if _, err := a.restartMacOSVMWithGrace(callCtx, vm.Name, grace); err != nil {
			return nil, err
		}
	} else if err := a.RestartVMWithDriver(vm.DriverID, vm.Name); err != nil {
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
	var req struct {
		VM string `json:"vm"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	vm, err := a.resolveAuthorizedComputerUseVMInfo(mgr, pluginID, req.VM)
	if err != nil {
		return nil, err
	}
	phase := a.effectiveVMPhase(vm)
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
	a.mu.Lock()
	svc := a.lifecycleSvc
	a.mu.Unlock()
	if svc == nil {
		if err := a.FinishInstall(vm.Name); err != nil {
			return nil, err
		}
		commitGuideHandoff(livePID > 0, livePID)
		a.markAgentSessionFinishInstallDone(vm.Ref().Key())
		if !a.hasActiveAgentSession(vm.Ref().Key()) {
			a.markInstallGuideRecheck(vm.Name)
		}
		return map[string]any{"ok": true, "vm": vm.Ref().Key()}, nil
	}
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
	a.emitLifecycleStateChanged()
	return result, nil
}

func (a *App) handleComputerUseVMTelemetry(_ context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	if mgr != nil && mgr.Broker() != nil {
		if err := mgr.Broker().Authorize(pluginID, "log:read"); err != nil {
			return nil, err
		}
	}
	var req struct {
		VM string `json:"vm"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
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

	a.telemetryMu.Lock()
	if st := a.vmTelemetry[key]; st != nil {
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
	a.telemetryMu.Unlock()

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
	var req struct {
		VM        string `json:"vm"`
		CloneName string `json:"clone_name"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	cloneName := strings.TrimSpace(req.CloneName)
	if cloneName == "" {
		return nil, errors.New("clone_name is required")
	}
	suffix, ok := strings.CutPrefix(cloneName, computerUseCloneRequestPrefix)
	if !ok || suffix == "" {
		return nil, errors.New("temporary MCP clone identifiers must begin with __agent- and include a suffix")
	}
	// Preserve the wire prefix used by released sidecars and register a valid VM name.
	cloneName = computerUseCloneNamePrefix + suffix
	vm, err := a.resolveAuthorizedComputerUseVMInfo(mgr, pluginID, req.VM)
	if err != nil {
		return nil, err
	}
	a.computerUseCloneMu.Lock()
	defer a.computerUseCloneMu.Unlock()
	if existing, listErr := a.listVMsInternal(ctx); listErr != nil {
		return nil, listErr
	} else if slices.ContainsFunc(existing, func(item driver.VMListItem) bool {
		return strings.EqualFold(item.Name, cloneName) && driver.CanonicalDriverID(item.DriverID) == driver.CanonicalDriverID(vm.DriverID)
	}) {
		return nil, fmt.Errorf("VM name %q is already taken", cloneName)
	}
	cloned, err := a.cloneVMCoWWithDriverInfo(vm.DriverID, vm.Name, cloneName)
	if err != nil {
		return nil, err
	}
	cloneRef := cloned.Ref()
	err = persistComputerUseOwnership(cloned, pluginID, cloneRef.Key())
	if err != nil {
		if cleanupErr := a.DeleteVMWithDriver(vm.DriverID, cloneName, false); cleanupErr != nil {
			return nil, errors.Join(err, fmt.Errorf("clean up unregistered clone %q: %w", cloneName, cleanupErr))
		}
		return nil, err
	}
	// The lifecycle service may not expose a newly-created VM until the next
	// inventory poll. Return the canonical reference immediately so callers can
	// start the clone without turning a successful clone into a false failure.
	a.markComputerUseOwnedVM(pluginID, cloneRef.Key(), true)
	return map[string]any{"vm": cloneRef.Key(), "name": cloneName, "driver_id": vm.DriverID, "state": "stopped", "owned": true}, nil
}

func (a *App) handleComputerUseVMDelete(ctx context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	var req struct {
		VM string `json:"vm"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	vm, err := a.resolveComputerUseVMInfo(req.VM)
	if err != nil {
		return nil, err
	}
	if !a.computerUseOwned(pluginID, vm.Ref().Key()) {
		return nil, a.computerUseHostError("not_authorized", "err.computer_use.not_owned", i18n.Vars{"name": vm.Name})
	}
	if vm.State == "running" {
		if err := a.stopVMWithDriverCtx(ctx, vm.DriverID, vm.Name, false); err != nil {
			if forceErr := a.stopVMWithDriverCtx(ctx, vm.DriverID, vm.Name, true); forceErr != nil {
				return nil, errors.Join(err, fmt.Errorf("force stop temporary VM %q: %w", vm.Name, forceErr))
			}
		}
	}
	if err := a.DeleteVMWithDriver(vm.DriverID, vm.Name, false); err != nil {
		return nil, err
	}
	removeComputerUseOwnership(vm.Directory)
	a.markComputerUseOwnedVM(pluginID, vm.Ref().Key(), false)
	return map[string]any{"ok": true}, nil
}

func (a *App) handleComputerUseVMSnapshotList(ctx context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	var req struct {
		VM string `json:"vm"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	vm, err := a.resolveAuthorizedComputerUseVMInfo(mgr, pluginID, req.VM)
	if err != nil {
		return nil, err
	}
	snapshots, err := a.ListSnapshotsWithDriver(vm.DriverID, vm.Name)
	if err != nil {
		return nil, err
	}
	return map[string]any{"snapshots": snapshots}, nil
}

func (a *App) handleComputerUseVMSnapshotCreate(_ context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	var req struct {
		VM   string `json:"vm"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	vm, err := a.resolveAuthorizedComputerUseVMInfo(mgr, pluginID, req.VM)
	if err != nil {
		return nil, err
	}
	if err := a.CreateSnapshotWithDriver(vm.DriverID, vm.Name, req.Name); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "name": strings.TrimSpace(req.Name)}, nil
}

func (a *App) handleComputerUseVMSnapshotRestore(_ context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	var req struct {
		VM   string `json:"vm"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	vm, err := a.resolveAuthorizedComputerUseVMInfo(mgr, pluginID, req.VM)
	if err != nil {
		return nil, err
	}
	if !a.computerUseOwned(pluginID, vm.Ref().Key()) {
		return nil, a.computerUseHostError("confirmation_required", "err.computer_use.restore_confirmation", i18n.Vars{"name": vm.Name})
	}
	if err := a.RestoreSnapshotWithDriver(vm.DriverID, vm.Name, req.Name); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "name": strings.TrimSpace(req.Name)}, nil
}

type computerUseHandler func(context.Context, json.RawMessage) (any, error)

func (a *App) authorizedComputerUseHandler(mgr *plugin.Manager, pluginID, permission, method string, run computerUseHandler) plugin.RPCRequestHandler {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		broker := mgr.Broker()
		if err := broker.Authorize(pluginID, permission); err != nil {
			if !strings.Contains(strings.ToLower(err.Error()), "rate limit") {
				a.abortAgentSessionsForPluginPermissionDenial(mgr, pluginID, parseVMRefFromRaw(raw), "permission_denied", method == "host/session.begin")
			}
			return nil, err
		}
		result, err := run(ctx, raw)
		if err != nil {
			broker.Audit(pluginID, "HOST_API_ERROR", method)
			return nil, err
		}
		broker.Audit(pluginID, "HOST_API", method)
		return result, nil
	}
}

// resolveComputerUseVM returns the VM and the console route Agent calls use.
// A VM whose driver serves its own console needs no host process; every other
// VM must be a running QMP-reachable process. It enforces #105 protected-phase
// confirmation and, for write operations, #103 session visibility and user takeover.
func (a *App) resolveComputerUseVM(ctx context.Context, mgr *plugin.Manager, pluginID, ref string, isWrite bool) (driver.VMInfo, consoleRoute, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return driver.VMInfo{}, consoleRoute{}, errors.New("VM reference is required")
	}
	vm, err := a.resolveAuthorizedComputerUseVMInfo(mgr, pluginID, ref)
	if err != nil {
		if strings.Contains(err.Error(), "not_authorized") {
			a.abortAgentSessionsForPluginPermissionDenial(mgr, pluginID, ref, "permission_denied", false)
		}
		return driver.VMInfo{}, consoleRoute{}, err
	}
	route, err := a.resolveConsoleRoute(vm)
	if err != nil {
		return driver.VMInfo{}, consoleRoute{}, err
	}
	current, ok := a.polledVMForDriver(vm.DriverID, vm.Name)
	if !ok || current.State != "running" {
		return driver.VMInfo{}, consoleRoute{}, a.computerUseHostError("vm_not_running", "err.computer_use.vm_not_running", i18n.Vars{"name": vm.Name})
	}
	if route.kind == consoleRouteQMP && (current.PID == nil || *current.PID <= 0) {
		return driver.VMInfo{}, consoleRoute{}, a.computerUseHostError("vm_not_running", "err.computer_use.vm_not_running", i18n.Vars{"name": vm.Name})
	}
	livePID := uint32(0)
	if current.PID != nil && *current.PID > 0 {
		livePID = uint32(*current.PID)
		a.bindAgentSessionPID(vm.Ref().Key(), livePID)
	}
	if vm.Phase == "" {
		if pr, ok := a.driverFor(vm).(driver.PhaseReporter); ok {
			pctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			phase, err := pr.Phase(pctx, vm.Name)
			cancel()
			// Only a driver without `driver/phase` has no protected phases; any
			// other failure must not pass for the normal phase.
			var rpcErr *plugin.RPCError
			if err != nil && !(errors.As(err, &rpcErr) && rpcErr.Code == plugin.RPCMethodNotFound) {
				return driver.VMInfo{}, consoleRoute{}, fmt.Errorf("read the guest phase of %s: %w", vm.Name, err)
			}
			vm.Phase = phase
		}
	}
	phase := computerUseVMPhase(vm)
	if phase != driver.PhaseNormal {
		if err := a.authorizeProtectedPhase(ctx, mgr, pluginID, vm, phase, false, false); err != nil {
			return driver.VMInfo{}, consoleRoute{}, err
		}
	}
	if isWrite {
		a.ensureAgentSessionForWrite(mgr, pluginID, vm)
		if livePID > 0 {
			a.bindAgentSessionPID(vm.Ref().Key(), livePID)
		}
		if err := a.checkUserTakeover(vm.Ref().Key(), vm.Name); err != nil {
			return driver.VMInfo{}, consoleRoute{}, err
		}
	}
	if vm.Directory == "" {
		vm.Directory = current.Dir
	}
	if route.kind == consoleRouteQMP && vm.Directory == "" {
		return driver.VMInfo{}, consoleRoute{}, fmt.Errorf("VM %q has no console directory", vm.Name)
	}
	route.vm = vm
	return vm, route, nil
}

func (a *App) resolveAuthorizedComputerUseVMInfo(mgr *plugin.Manager, pluginID, ref string) (driver.VMInfo, error) {
	vm, err := a.resolveComputerUseVMInfo(ref)
	if err != nil {
		return driver.VMInfo{}, err
	}
	if !a.computerUseVMAccessEnabled(mgr, pluginID, vm.Ref().Key()) {
		return driver.VMInfo{}, a.computerUseHostError("not_authorized", "err.computer_use.access_disabled", i18n.Vars{"name": vm.Name})
	}
	return vm, nil
}

func (a *App) computerUseHostError(code, key string, params i18n.Vars) error {
	return fmt.Errorf("%s: %s", code, i18n.M(a.computerUseLocale(), key, params))
}

func (a *App) computerUseLocale() i18n.Locale {
	a.mu.Lock()
	raw := i18n.ZhCN
	if a.cfg != nil {
		raw = a.cfg.Locale
	}
	a.mu.Unlock()
	return i18n.EffectiveLocale(raw)
}

func (a *App) computerUseVMAccessEnabled(mgr *plugin.Manager, pluginID, vmKey string) bool {
	return computerUseVMAccessEnabled(mgr, pluginID, vmKey) || a.computerUseOwned(pluginID, vmKey) || a.hasEphemeralVMAccess(pluginID, vmKey)
}

func (a *App) computerUseOwned(pluginID, vmKey string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.computerUseOwnedVMs != nil && a.computerUseOwnedVMs[pluginID] != nil && a.computerUseOwnedVMs[pluginID][vmKey]
}

func (a *App) markComputerUseOwnedVM(pluginID, vmKey string, owned bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.computerUseOwnedVMs == nil {
		a.computerUseOwnedVMs = make(map[string]map[string]bool)
	}
	if a.computerUseOwnedVMs[pluginID] == nil {
		a.computerUseOwnedVMs[pluginID] = make(map[string]bool)
	}
	if owned {
		a.computerUseOwnedVMs[pluginID][vmKey] = true
	} else {
		delete(a.computerUseOwnedVMs[pluginID], vmKey)
	}
}

func (a *App) forgetComputerUseOwnedVM(vmKey string) {
	vmKey = strings.TrimSpace(vmKey)
	if vmKey == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for pluginID, owned := range a.computerUseOwnedVMs {
		delete(owned, vmKey)
		if len(owned) == 0 {
			delete(a.computerUseOwnedVMs, pluginID)
		}
	}
}

func writeComputerUseOwnership(vmDir, pluginID, vmKey string) error {
	vmDir = strings.TrimSpace(vmDir)
	pluginID = strings.TrimSpace(pluginID)
	vmKey = strings.TrimSpace(vmKey)
	if vmDir == "" || pluginID == "" || vmKey == "" {
		return errors.New("temporary VM ownership metadata is incomplete")
	}
	data, err := json.Marshal(computerUseOwnership{Version: 1, PluginID: pluginID, VMKey: vmKey})
	if err != nil {
		return err
	}
	path := filepath.Join(vmDir, computerUseOwnershipFile)
	file, err := os.CreateTemp(vmDir, computerUseOwnershipFile+".tmp-")
	if err != nil {
		return fmt.Errorf("stage temporary VM ownership marker: %w", err)
	}
	tempPath := file.Name()
	defer os.Remove(tempPath)
	if _, err := file.Write(append(data, '\n')); err != nil {
		_ = file.Close()
		return fmt.Errorf("write temporary VM ownership marker: %w", err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return fmt.Errorf("sync temporary VM ownership marker: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close temporary VM ownership marker: %w", err)
	}
	if err := os.Link(tempPath, path); err != nil {
		return fmt.Errorf("publish temporary VM ownership marker: %w", err)
	}
	return nil
}

func removeComputerUseOwnership(vmDir string) {
	if strings.TrimSpace(vmDir) == "" {
		return
	}
	_ = os.Remove(filepath.Join(vmDir, computerUseOwnershipFile))
}

func readComputerUseOwnership(vm driver.VMInfo) (computerUseOwnership, bool) {
	if vm.Directory == "" || !isComputerUseCloneName(vm.Name) {
		return computerUseOwnership{}, false
	}
	raw, err := os.ReadFile(filepath.Join(vm.Directory, computerUseOwnershipFile))
	if err != nil {
		return computerUseOwnership{}, false
	}
	var marker computerUseOwnership
	if json.Unmarshal(raw, &marker) != nil || marker.Version != 1 || marker.PluginID == "" || marker.VMKey != vm.Ref().Key() {
		return computerUseOwnership{}, false
	}
	return marker, true
}

func (a *App) restoreComputerUseOwnedVMs(ctx context.Context) error {
	vms, err := a.listVMsInternal(ctx)
	if err != nil {
		return err
	}
	a.syncComputerUseOwnership(vms)
	if err := a.requireWritableDataRoot(); err != nil {
		return err
	}
	var cleanupErrors []error
	for _, item := range vms {
		vm := driver.VMInfo{Name: item.Name, DriverID: item.DriverID, Directory: item.Dir}
		marker, ok := readComputerUseOwnership(vm)
		if !ok {
			continue
		}
		if item.State == "running" {
			stopCtx, stopCancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			err := a.stopVMWithDriverCtx(stopCtx, item.DriverID, item.Name, false)
			stopCancel()
			if err != nil {
				forceCtx, forceCancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
				forceErr := a.stopVMWithDriverCtx(forceCtx, item.DriverID, item.Name, true)
				forceCancel()
				if forceErr != nil {
					cleanupErrors = append(cleanupErrors, errors.Join(
						fmt.Errorf("stop orphaned temporary VM %q: %w", item.Name, err),
						fmt.Errorf("force stop orphaned temporary VM %q: %w", item.Name, forceErr),
					))
					continue
				}
			}
		}
		if err := a.DeleteVMWithDriver(item.DriverID, item.Name, false); err != nil {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("delete orphaned temporary VM %q: %w", item.Name, err))
			continue
		}
		a.markComputerUseOwnedVM(marker.PluginID, vm.Ref().Key(), false)
	}
	return errors.Join(cleanupErrors...)
}

func persistComputerUseOwnership(vm driver.VMInfo, pluginID, vmKey string) error {
	if vm.Directory == "" {
		return errors.New("temporary clone directory is unavailable")
	}
	if err := writeComputerUseOwnership(vm.Directory, pluginID, vmKey); err != nil {
		return err
	}
	marker, ok := readComputerUseOwnership(vm)
	if !ok || marker.PluginID != pluginID {
		return errors.New("temporary VM ownership marker could not be verified")
	}
	return nil
}

func (a *App) syncComputerUseOwnership(vms []driver.VMListItem) {
	for _, item := range vms {
		vm := driver.VMInfo{Name: item.Name, DriverID: item.DriverID, Directory: item.Dir}
		if vm.Directory == "" || !isComputerUseCloneName(vm.Name) {
			continue
		}
		marker, ok := readComputerUseOwnership(vm)
		if ok {
			a.markComputerUseOwnedVM(marker.PluginID, marker.VMKey, true)
			continue
		}
		key := vm.Ref().Key()
		a.mu.Lock()
		var pluginIDs []string
		for pluginID, owned := range a.computerUseOwnedVMs {
			if owned[key] {
				pluginIDs = append(pluginIDs, pluginID)
			}
		}
		a.mu.Unlock()
		for _, pluginID := range pluginIDs {
			if err := writeComputerUseOwnership(vm.Directory, pluginID, key); err == nil {
				break
			}
		}
	}
}

func computerUseVMPhase(vm driver.VMInfo) string {
	switch vm.Phase {
	case driver.PhaseInstaller, driver.PhaseRecovery:
		return vm.Phase
	}
	if vmInfoBool(vm, "has_installer") {
		return "installer"
	}
	if driver.CanonicalDriverID(vm.DriverID) == driver.BuiltinReimsMacOSDriverID {
		if isRecoveryMarkerActive(vm.Directory) {
			return "recovery"
		}
		return "normal"
	}
	if vmInfoBool(vm, "recovery_mode") {
		return "recovery"
	}
	return "normal"
}

// computerUseAccessSetting records the user's per-VM consent. Only the host
// settings UI may write it; the plugin bridge rejects it.
const computerUseAccessSetting = "allow_ai_access"

func computerUseVMAccessEnabled(mgr *plugin.Manager, pluginID, vmKey string) bool {
	if mgr == nil || strings.TrimSpace(pluginID) == "" || strings.TrimSpace(vmKey) == "" {
		return false
	}
	return mgr.SavedBoolSetting(pluginID, vmKey, computerUseAccessSetting)
}

// resolveComputerUseVMInfo accepts the bare VM name used by the UI and the
// canonical driverID:name reference returned by the VM list and resource APIs.
func (a *App) resolveComputerUseVMInfo(ref string) (driver.VMInfo, error) {
	ref = strings.TrimSpace(ref)
	if parsed, ok := driver.ParseVMRef(ref); ok {
		return a.resolveVMInfo(parsed.DriverID, parsed.Name)
	}
	return a.resolveVMInfo("", ref)
}

func (a *App) handleComputerUseScreenshot(ctx context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	var req struct {
		VM     string `json:"vm"`
		Region *struct {
			X      int `json:"x"`
			Y      int `json:"y"`
			Width  int `json:"width"`
			Height int `json:"height"`
		} `json:"region"`
		MaxEdge *int   `json:"max_edge"`
		Format  string `json:"format"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	outFormat := strings.ToLower(strings.TrimSpace(req.Format))
	if outFormat == "" {
		outFormat = "jpeg"
	}
	if outFormat != "jpeg" && outFormat != "png" {
		return nil, fmt.Errorf("unsupported screenshot format %q (want jpeg or png)", req.Format)
	}
	var cropRect *image.Rectangle
	if req.Region != nil {
		if req.Region.X < 0 || req.Region.Y < 0 || req.Region.Width <= 0 || req.Region.Height <= 0 {
			return nil, errors.New("region requires non-negative x,y and positive width,height")
		}
		r := image.Rect(req.Region.X, req.Region.Y, req.Region.X+req.Region.Width, req.Region.Y+req.Region.Height)
		cropRect = &r
	}
	maxEdge := computerUsePreviewWidth
	if cropRect != nil {
		maxEdge = 0 // keep cropped ROI at lossless native resolution unless caller sets max_edge
	}
	if req.MaxEdge != nil {
		if *req.MaxEdge < 0 || *req.MaxEdge > 16384 {
			return nil, fmt.Errorf("invalid max_edge %d", *req.MaxEdge)
		}
		maxEdge = *req.MaxEdge
	}

	vm, route, err := a.resolveComputerUseVM(ctx, mgr, pluginID, req.VM, false)
	if err != nil {
		return nil, err
	}
	callCtx, cancelCall := a.withSessionContext(ctx, vm.Ref().Key())
	defer cancelCall()

	captureEdge := maxEdge
	if cropRect != nil {
		captureEdge = 0 // ask driver for native frame so source-pixel region aligns
	}
	path, frameFormat, cleanup, err := a.consoleCapture(callCtx, route, captureEdge)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	sourceSize, err := thumb.Size(path, frameFormat)
	if err != nil {
		return nil, err
	}

	var (
		frame      image.Image
		actualCrop image.Rectangle
		blank      bool
	)
	if cropRect == nil && outFormat == "jpeg" && maxEdge == computerUsePreviewWidth {
		frame, blank, err = thumb.LoadPreviewFrame(path, frameFormat, computerUsePreviewWidth)
	} else {
		frame, actualCrop, blank, err = thumb.LoadRegionFrame(path, frameFormat, cropRect, maxEdge)
	}
	if err != nil {
		return nil, err
	}

	var encoded []byte
	mimeType := "image/jpeg"
	if outFormat == "png" {
		mimeType = "image/png"
		encoded, err = thumb.PNG(frame)
	} else {
		encoded, err = thumb.JPEG(frame, 84)
	}
	if err != nil {
		return nil, err
	}
	bounds := frame.Bounds()
	resp := map[string]any{
		"mime_type":     mimeType,
		"width":         bounds.Dx(),
		"height":        bounds.Dy(),
		"source_width":  sourceSize.X,
		"source_height": sourceSize.Y,
		"blank":         blank,
		"data":          base64.StdEncoding.EncodeToString(encoded),
	}
	if cropRect != nil {
		resp["region"] = map[string]int{
			"x":      actualCrop.Min.X,
			"y":      actualCrop.Min.Y,
			"width":  actualCrop.Dx(),
			"height": actualCrop.Dy(),
		}
	}
	return resp, nil
}

func (a *App) handleComputerUsePointer(ctx context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	var req struct {
		VM         string `json:"vm"`
		Action     string `json:"action"`
		X          int    `json:"x"`
		Y          int    `json:"y"`
		Width      int    `json:"width"`
		Height     int    `json:"height"`
		Button     string `json:"button"`
		Down       *bool  `json:"down"`
		Delta      int    `json:"delta"`
		Horizontal bool   `json:"horizontal"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	vm, route, err := a.resolveComputerUseVM(ctx, mgr, pluginID, req.VM, true)
	if err != nil {
		return nil, err
	}
	callCtx, cancelCall := a.withSessionContext(ctx, vm.Ref().Key())
	defer cancelCall()
	if err := a.consolePointer(callCtx, route, driver.ConsolePointerRequest{
		Action: req.Action, X: req.X, Y: req.Y, Width: req.Width, Height: req.Height,
		Button: req.Button, Down: req.Down, Delta: req.Delta, Horizontal: req.Horizontal,
	}); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

func (a *App) handleComputerUseKey(ctx context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	var req struct {
		VM        string   `json:"vm"`
		Key       string   `json:"key"`
		Modifiers []string `json:"modifiers"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.Key) == "" {
		return nil, errors.New("key is required")
	}
	vm, route, err := a.resolveComputerUseVM(ctx, mgr, pluginID, req.VM, true)
	if err != nil {
		return nil, err
	}
	callCtx, cancelCall := a.withSessionContext(ctx, vm.Ref().Key())
	defer cancelCall()
	if err := a.consoleKey(callCtx, route, req.Key, req.Modifiers); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

func (a *App) handleComputerUseType(ctx context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	var req struct {
		VM   string `json:"vm"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	if len(req.Text) == 0 || !utf8.ValidString(req.Text) {
		return nil, errors.New("text must be non-empty valid UTF-8")
	}
	if utf8.RuneCountInString(req.Text) > computerUseMaxTextRunes {
		return nil, fmt.Errorf("text exceeds %d characters", computerUseMaxTextRunes)
	}
	vm, route, err := a.resolveComputerUseVM(ctx, mgr, pluginID, req.VM, true)
	if err != nil {
		return nil, err
	}
	if route.kind == consoleRouteQMP {
		// Typing below uses the host's own console; agents need the plugin on.
		if _, err := a.computerUseService(); err != nil {
			return nil, err
		}
	}
	callCtx, cancelCall := a.withSessionContext(ctx, vm.Ref().Key())
	defer cancelCall()
	if err := callCtx.Err(); err != nil {
		return nil, err
	}
	n, err := a.injectTextIntoVMForDriver(vm.DriverID, vm.Name, vm.Directory, req.Text, false, true)
	if err != nil {
		return nil, err
	}
	return map[string]any{"characters": n}, nil
}
