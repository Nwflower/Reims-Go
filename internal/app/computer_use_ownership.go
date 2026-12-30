package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/console"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/plugin"
	vmsvc "github.com/Nwflower/reims-go/internal/service/vm"
	"github.com/Nwflower/reims-go/internal/service/vmuse"
	"github.com/Nwflower/reims-go/internal/service/vmuse/agent"
)

func hotScope(a *App, dir string) vmuse.Scope {
	a.mu.Lock()
	s := vmuse.Scope{Revision: a.controlGen, Service: a.lifecycleSvc}
	if a.cfg != nil {
		s.Runtime = a.cfg.ActiveRuntime + "|" + a.cfg.RuntimeChannel
	}
	a.mu.Unlock()
	if svc, err := a.computerUseService(); err == nil {
		if m, ok := svc.(*console.Manager); ok {
			s.ConsoleGen = m.Generation(dir)
		}
	}
	return s
}

func hotLookup(a *App, ctx context.Context, ref string) agent.Lookup {
	scan, fresh := agent.Inventory(ctx, ref, func() vmsvc.Scan { return readSnapshot(a, ctx) }, func() (vmsvc.Observation, error) { return observeInventory(a) })
	a.mu.Lock()
	root := a.hostAPI.traceRootLocked(a.shell.dataRootGen)
	if expected, _ := ctx.Value(callerScope{}).(*vmuse.Root); expected != nil {
		root = expected
	}
	a.mu.Unlock()
	return agent.Lookup{Root: root, Scan: scan, Fresh: fresh, Scope: func(dir string) vmuse.Scope { return hotScope(a, dir) }, Resolve: a.resolveVMInfoContext, Current: func(row *driver.VMListItem) bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		if root != a.hostAPI.traceRoot || scan.Key.Service != nil && (scan.Key.Service != a.lifecycleSvc || scan.Key.Generation != a.shell.dataRootGen) {
			return false
		}
		// A wake alone is not evidence of replacement. A newer observation
		// of a missing or different process must fence both Show and cleanup.
		if row == nil || max(a.vm.observed.Order, a.vm.preview.Order) <= scan.Order {
			return true
		}
		latest, ok := a.vm.live[driver.NewVMRef(row.DriverID, row.Name).Key()]
		if p := a.vm.preview; p.Order > a.vm.observed.Order {
			latest, ok = p.Lookup(row.DriverID, row.Name)
		}
		return ok && latest.Dir == row.Dir && latest.RunningPID() == row.RunningPID()
	}}
}

func checkAccess(a *App, ctx context.Context, mgr *plugin.Manager, id string, vm driver.VMInfo) error {
	defer vmuse.StartSpan(ctx, vmuse.HostAuth).End()
	if !a.computerUseVMAccessForVM(mgr, id, vm) {
		return a.computerUseHostError("not_authorized", "err.computer_use.access_disabled", i18n.Vars{"name": vm.Name})
	}
	if err := a.checkUserTakeover(vm.Ref().Key(), vm.Name, ctx); err != nil {
		return err
	}
	if phase := computerUseVMPhase(vm); phase != driver.PhaseNormal {
		return a.authorizeProtectedPhase(ctx, mgr, id, vm, phase, false, false)
	}
	return ctx.Err()
}

func (a *App) resolveComputerUseVM(ctx context.Context, mgr *plugin.Manager, pluginID, ref string, isWrite bool) (driver.VMInfo, consoleRoute, error) {
	return a.resolveAdmittedConsole(ctx, mgr, pluginID, ref, isWrite, nil)
}

func (a *App) resolveAdmittedConsole(ctx context.Context, mgr *plugin.Manager, pluginID, ref string, isWrite bool, admit func(consoleRoute) error) (driver.VMInfo, consoleRoute, error) {
	guard := requestGuard(ctx, a, mgr)
	lookup := hotLookup(a, ctx, ref)
	vm, b, err := lookup.Info(ctx, ref)
	if err != nil {
		return vm, consoleRoute{}, err
	}
	key := vm.Ref().Key()
	if !a.computerUseVMAccessForVM(mgr, pluginID, vm) {
		a.handlePluginPermissionDeniedForVMGuarded(mgr, pluginID, key, vm.Name, "permission_denied", guard, 0, ctx)
		return vm, consoleRoute{}, a.computerUseHostError("not_authorized", "err.computer_use.access_disabled", i18n.Vars{"name": vm.Name})
	}
	route, err := a.resolveConsoleRoute(vm)
	if err != nil {
		return vm, route, err
	}
	current, ok := lookup.Scan.Lookup(vm.DriverID, vm.Name)
	if !ok || current.State != "running" || route.kind == consoleRouteQMP && current.RunningPID() == 0 {
		return vm, route, a.computerUseHostError("vm_not_running", "err.computer_use.vm_not_running", i18n.Vars{"name": vm.Name})
	}
	if vm.Directory == "" {
		vm.Directory = current.Dir
	}
	if route.kind == consoleRouteQMP && (vm.Directory == "" || current.Dir != "" && vm.Directory != current.Dir) {
		return vm, route, errors.New("VM console directory mismatch")
	}
	vm, err = agent.StrictPhase(ctx, a.driverFor(vm), vm)
	if err != nil {
		return vm, route, err
	}
	if route.kind == consoleRouteQMP && vm.Phase == "" {
		return vm, route, errors.New("unknown guest phase")
	}
	if err = checkAccess(a, ctx, mgr, pluginID, vm); err != nil {
		return vm, route, err
	}

	cached := b.Token != ""
	if route.kind == consoleRouteQMP && !cached {
		current.Dir = vm.Directory
		b, err = lookup.Bind(ctx, current, vm)
		if err != nil {
			return vm, route, err
		}
	}
	route.vm, route.binding = vm, b
	if err := ctx.Err(); err != nil {
		return vm, route, err
	}
	if admit != nil {
		if err := admit(route); err != nil {
			return vm, route, err
		}
	}
	if isWrite {
		route.writer = pluginID
	}
	if err := route.pinSession(ctx, a, mgr, guard); err != nil {
		return vm, route, err
	}
	if pid := current.RunningPID(); pid > 0 {
		a.bindAgentSessionPID(key, uint32(pid), lookup.Scan.Observation, ctx)
	}
	route.guard.Instance = b.Token
	route.guard.Identity = func() error {
		if !lookup.Current(&current) {
			if route.kind == consoleRouteQMP {
				if err := b.Process.Check(); err != nil {
					return err
				}
			}
			return context.Canceled
		}
		if route.kind == consoleRouteQMP {
			return b.CheckRelease(current, hotScope(a, vm.Directory))
		}
		return nil
	}
	route.guard.Verify = func(c context.Context) error {
		if c.Err() != nil {
			return c.Err()
		}
		if isWrite && !route.active(a, key) {
			return context.Canceled
		}
		if mgr != nil && isWrite {
			if err := agent.CheckPermissions(mgr, pluginID, []string{"qmp:write"}); err != nil {
				return err
			}
		}
		if err := route.guard.Identity(); err != nil {
			return err
		}
		if err := b.CheckConfig(); err != nil {
			return err
		}
		if isWrite {
			if err := b.Process.Writable(); err != nil {
				return err
			}
		}
		row, ok := readSnapshot(a, c).Lookup(vm.DriverID, vm.Name)
		if !ok || row.State != "running" || row.RunningPID() != current.RunningPID() || row.Dir != current.Dir || cached && row.Phase != vm.Phase {
			return errors.New("VM state changed")
		}
		if !cached && route.kind == consoleRouteQMP {
			fresh, err := a.resolveVMInfoContext(c, vm.DriverID, vm.Name)
			if err != nil {
				return err
			}
			fresh, err = agent.StrictPhase(c, a.driverFor(fresh), fresh)
			if err != nil || fresh.PID != nil && *fresh.PID != current.RunningPID() || fresh.Directory != vm.Directory || fresh.State != "running" || fresh.Phase != vm.Phase {
				return errors.New("cannot verify current guest phase")
			}
			return route.checkCurrent(a, c, mgr, pluginID, fresh)
		}
		return route.checkCurrent(a, c, mgr, pluginID, vm)
	}
	route.guard.Warn = func() { b.Process.Block(); a.emitLog("plugin", "release_unconfirmed: "+key) }
	return vm, route, nil
}

func (r consoleRoute) checkCurrent(a *App, c context.Context, mgr *plugin.Manager, id string, vm driver.VMInfo) error {
	if err := checkAccess(a, c, mgr, id, vm); err != nil {
		return err
	}
	if r.writer != "" && !r.active(a, vm.Ref().Key()) {
		return context.Canceled
	}
	return c.Err()
}

// Caller holds sessions.mu and App.mu in that order.
func (r consoleRoute) validLocked(a *App, key string) bool {
	s := a.sessions.active[key]
	if r.writer != "" && (s == nil || s.pluginID != r.writer || s.controlGen != r.generation || a.controlGen != r.generation) {
		return false
	}
	return s == r.session && (s == nil || !s.pausedForUser && !s.takeoverPaused && (s.ctx == nil || s.ctx.Err() == nil))
}
func (r consoleRoute) active(a *App, key string) bool {
	a.sessions.mu.Lock()
	defer a.sessions.mu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	return r.validLocked(a, key)
}

func consoleContext(a *App, ctx context.Context, route consoleRoute) (context.Context, context.CancelFunc) {
	key := route.vm.Ref().Key()
	a.sessions.mu.Lock()
	defer a.sessions.mu.Unlock()
	// A reader starting without a session may race the first writer.
	if route.writer == "" && route.session == nil {
		route.session = a.sessions.active[key]
	}
	var session context.Context
	if s := route.session; s != nil {
		session = s.ctx
	}
	c, cancel := a.vm.typing.calls.Start(ctx, key, session)
	a.mu.Lock()
	if !route.validLocked(a, key) {
		cancel()
	}
	a.mu.Unlock()
	return console.BindInput(route.binding.WithDisplay(c), route.guard.Instance, route.guard.Verify, route.guard.Identity, route.guard.Warn), cancel
}

func (a *App) resolveAuthorizedComputerUseVMInfo(ctx context.Context, mgr *plugin.Manager, pluginID, ref string) (driver.VMInfo, error) {
	vm, err := a.resolveComputerUseVMInfoContext(vmuse.Background(ctx), ref)
	if err != nil {
		return driver.VMInfo{}, err
	}
	defer vmuse.StartSpan(ctx, vmuse.HostAuth).End()
	if !a.computerUseVMAccessForVM(mgr, pluginID, vm) {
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
	return a.computerUseVMAccessPolicy(mgr, pluginID, vmKey, nil) || a.computerUseOwned(pluginID, vmKey) || a.hasEphemeralVMAccess(pluginID, vmKey)
}

func (a *App) computerUseVMAccessForVM(mgr *plugin.Manager, pluginID string, vm driver.VMInfo) bool {
	vmKey := vm.Ref().Key()
	if a.computerUseVMAccessPolicy(mgr, pluginID, vmKey, &vm) || a.hasEphemeralVMAccess(pluginID, vmKey) {
		return true
	}
	if !a.computerUseOwned(pluginID, vmKey) {
		return false
	}
	marker, ok := agent.ReadOwnership(vm)
	return mgr == nil || ok && marker.PluginID == pluginID
}

func (a *App) computerUseOwned(pluginID, vmKey string) bool {
	h := a.hostAPISvc()
	h.ownedMu.Lock()
	defer h.ownedMu.Unlock()
	return h.computerUseOwnedVMs != nil && h.computerUseOwnedVMs[pluginID] != nil && h.computerUseOwnedVMs[pluginID][vmKey]
}

func (a *App) markComputerUseOwnedVM(pluginID, vmKey string, owned bool) {
	h := a.hostAPISvc()
	h.ownedMu.Lock()
	defer h.ownedMu.Unlock()
	if h.computerUseOwnedVMs == nil {
		h.computerUseOwnedVMs = make(map[string]map[string]bool)
	}
	if h.computerUseOwnedVMs[pluginID] == nil {
		h.computerUseOwnedVMs[pluginID] = make(map[string]bool)
	}
	if owned {
		h.computerUseOwnedVMs[pluginID][vmKey] = true
	} else {
		delete(h.computerUseOwnedVMs[pluginID], vmKey)
	}
}

func (a *App) forgetComputerUseOwnedVM(vmKey string) {
	vmKey = strings.TrimSpace(vmKey)
	if vmKey == "" {
		return
	}
	h := a.hostAPISvc()
	h.ownedMu.Lock()
	defer h.ownedMu.Unlock()
	for pluginID, owned := range h.computerUseOwnedVMs {
		delete(owned, vmKey)
		if len(owned) == 0 {
			delete(h.computerUseOwnedVMs, pluginID)
		}
	}
}

func writeComputerUseOwnership(dir, id, key, source string) error {
	return agent.WriteOwnership(dir, id, key, source)
}

func (a *App) restoreComputerUseOwnedVMs(ctx context.Context) error {
	vms, err := recheckVMs(a, ctx)
	if err != nil {
		return err
	}
	a.syncComputerUseOwnership(vms)
	if err := a.requireWritableDataRoot(); err != nil {
		return err
	}
	var cleanupErrors []error
	for _, item := range vms {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		vm := driver.VMInfo{Name: item.Name, DriverID: item.DriverID, Directory: item.Dir}
		marker, ok := agent.ReadOwnership(vm)
		if !ok {
			continue
		}
		if item.State == "running" {
			stopCtx, stopCancel := context.WithTimeout(ctx, 30*time.Second)
			err := a.stopVM(stopCtx, item.DriverID, item.Name, false)
			stopCancel()
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				forceCtx, forceCancel := context.WithTimeout(ctx, 30*time.Second)
				forceErr := a.stopVM(forceCtx, item.DriverID, item.Name, true)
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
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := a.deleteVMContext(ctx, item.DriverID, item.Name, false); err != nil {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("delete orphaned temporary VM %q: %w", item.Name, err))
			continue
		}
		a.markComputerUseOwnedVM(marker.PluginID, vm.Ref().Key(), false)
	}
	return errors.Join(cleanupErrors...)
}

func (a *App) syncComputerUseOwnership(vms []driver.VMListItem) {
	for _, item := range vms {
		vm := driver.VMInfo{Name: item.Name, DriverID: item.DriverID, Directory: item.Dir}
		if vm.Directory == "" {
			continue
		}
		marker, ok := agent.ReadOwnership(vm)
		if ok {
			a.markComputerUseOwnedVM(marker.PluginID, marker.VMKey, true)
			continue
		}
		key := vm.Ref().Key()
		h := a.hostAPISvc()
		h.ownedMu.Lock()
		var pluginIDs []string
		for pluginID, owned := range h.computerUseOwnedVMs {
			if owned[key] {
				pluginIDs = append(pluginIDs, pluginID)
			}
		}
		h.ownedMu.Unlock()
		for _, pluginID := range pluginIDs {
			// The source VM is no longer known on this repair path (the marker
			// was lost), so write an empty source: no fallback, same as before.
			if err := writeComputerUseOwnership(vm.Directory, pluginID, key, ""); err == nil {
				break
			}
		}
	}
}

func computerUseVMPhase(vm driver.VMInfo) string {
	mac := driver.CanonicalDriverID(vm.DriverID) == driver.BuiltinReimsMacOSDriverID
	if mac && isRecoveryMarkerActive(vm.Directory) {
		return driver.PhaseRecovery
	}
	switch vm.Phase {
	case driver.PhaseInstaller, driver.PhaseRecovery:
		return vm.Phase
	}
	if vmInfoBool(vm, "has_installer") {
		return "installer"
	}
	if !mac && vmInfoBool(vm, "recovery_mode") {
		return "recovery"
	}
	return "normal"
}

// computerUseAccessSetting records the user's per-VM consent. Only the host
// settings UI may write it; the plugin bridge rejects it.
const computerUseAccessSetting = "allow_ai_access"

// The settings UI and the access gate must apply the same eligibility check.
func pluginDeclaresAIAccess(mgr *plugin.Manager, pluginID string) bool {
	if mgr == nil || strings.TrimSpace(pluginID) == "" {
		return false
	}
	info, ok := mgr.Registry().ManifestOf(pluginID)
	if !ok || info.Settings == nil {
		return false
	}
	prop, ok := info.Settings.Properties[computerUseAccessSetting]
	return ok && prop.Type == "boolean"
}

func isUnmanagedHostVM(vm driver.VMInfo) bool {
	if vm.DriverData == nil {
		return false
	}
	managed, hasManaged := vm.DriverData["managed"].(bool)
	ownership, _ := vm.DriverData["ownership"].(string)
	return hasManaged && !managed && strings.EqualFold(strings.TrimSpace(ownership), "host")
}

// computerUseVMAccessPolicy evaluates 3-state per-VM AI access:
//   - explicit user setting (true/false) always wins;
//   - unset defaults to true for managed VMs when the plugin declares
//     allow_ai_access (the user installed and enabled the AI plugin);
//   - unset defaults to false for unmanaged host VMs (e.g. default host WSL
//     distros with /mnt/c access) and plugins without an allow_ai_access schema.
func (a *App) computerUseVMAccessPolicy(mgr *plugin.Manager, pluginID, vmKey string, vm *driver.VMInfo) bool {
	if mgr == nil || strings.TrimSpace(pluginID) == "" || strings.TrimSpace(vmKey) == "" {
		return false
	}
	if val, explicit := mgr.SavedBoolSettingState(pluginID, vmKey, computerUseAccessSetting); explicit {
		return val
	}
	if !pluginDeclaresAIAccess(mgr, pluginID) {
		return false
	}
	if vm == nil {
		return a.computerUseDefaultVMAccess(vmKey)
	}
	return !isUnmanagedHostVM(*vm)
}

func (a *App) computerUseDefaultVMAccess(vmKey string) bool {
	vm, err := a.resolveComputerUseVMInfo(vmKey)
	if err != nil {
		return false
	}
	return !isUnmanagedHostVM(vm)
}

// computerUseSourceVM returns the driver-qualified key of the VM a temporary
// clone was taken from, or "" when the clone records no usable source. Only
// MCP-owned clones carry an ownership marker, so any other VM has no fallback.
func (a *App) computerUseSourceVM(vm driver.VMInfo) string {
	marker, ok := agent.ReadOwnership(vm)
	if !ok {
		return ""
	}
	source := strings.TrimSpace(marker.SourceVM)
	if source == "" || source == vm.Ref().Key() {
		return ""
	}
	normalized, ok := driver.ParseVMRef(source)
	if !ok {
		return ""
	}
	return normalized.Key()
}

// computerUseSecretSetting reads one secret for a VM. A temporary clone owns no
// vm settings, so a value it does not have falls back to the source VM's copy
// while that source still allows MCP access. The fallback reads the single
// stored secret instead of copying it, so revoking access to the source also
// revokes it for its clones and no secret is left behind when a clone is
// disposed. A source that no longer exists resolves to nothing.
func (a *App) computerUseSecretSetting(ctx context.Context, mgr *plugin.Manager, pluginID string, vm driver.VMInfo, key string) (string, error) {
	value, err := mgr.SecretSetting(pluginID, vm.Ref().Key(), key)
	if err == nil {
		return value, nil
	}
	if !errors.Is(err, plugin.ErrSecretEmpty) {
		return "", err
	}
	sourceVM, ok := a.computerUseAuthorizedSource(ctx, mgr, pluginID, vm)
	if !ok {
		return "", err
	}
	value, err = mgr.SecretSetting(pluginID, sourceVM.Ref().Key(), key)
	if err != nil {
		return "", err
	}
	// A system credential prompt can outlive the clone's grant or source.
	if latest, ok := a.computerUseAuthorizedSource(ctx, mgr, pluginID, vm); !ok || latest.Ref() != sourceVM.Ref() || latest.Directory != sourceVM.Directory {
		return "", plugin.ErrSecretEmpty
	}
	return value, nil
}

// computerUseAuthorizedSource resolves a clone's source VM and confirms the
// source still grants MCP access. It reports false when the clone has no
// recorded source, the source is gone, or access to the source was revoked.
func (a *App) computerUseAuthorizedSource(ctx context.Context, mgr *plugin.Manager, pluginID string, vm driver.VMInfo) (driver.VMInfo, bool) {
	source := a.computerUseSourceVM(vm)
	if source == "" {
		return driver.VMInfo{}, false
	}
	ref, ok := driver.ParseVMRef(source)
	if !ok {
		return driver.VMInfo{}, false
	}
	sourceVM, err := a.resolveVMInfoContext(vmuse.Background(ctx), ref.DriverID, ref.Name)
	if err != nil {
		return driver.VMInfo{}, false
	}
	if !a.computerUseVMAccessPolicy(mgr, pluginID, source, &sourceVM) {
		return driver.VMInfo{}, false
	}
	return sourceVM, true
}

// computerUseSSHUser resolves the SSH login name for a VM. A temporary clone
// has neither its own settings nor a copied .reims-go-ssh-user file, so it
// borrows the source's user while the source still allows MCP access.
func (a *App) computerUseSSHUser(ctx context.Context, mgr *plugin.Manager, pluginID string, vm driver.VMInfo) string {
	if username := a.sshUserForVM(ctx, mgr, pluginID, vm); username != "" {
		return username
	}
	sourceVM, ok := a.computerUseAuthorizedSource(ctx, mgr, pluginID, vm)
	if !ok {
		return ""
	}
	return a.sshUserForVM(ctx, mgr, pluginID, sourceVM)
}

func (a *App) sshUserForVM(ctx context.Context, mgr *plugin.Manager, pluginID string, vm driver.VMInfo) string {
	username := readSSHUser(vm.Directory, os.ReadFile)
	if mgr != nil {
		settings := mgr.GetSettings(pluginID, vm.Ref().Key(), false)
		if configured, ok := settings["username"].(string); ok && strings.TrimSpace(configured) != "" {
			username = strings.TrimSpace(configured)
		}
	}
	return strings.TrimSpace(username)
}

// resolveComputerUseVMInfo accepts the bare VM name used by the UI and the
// canonical driverID:name reference returned by the VM list and resource APIs.
func (a *App) resolveComputerUseVMInfo(ref string) (driver.VMInfo, error) {
	return a.resolveComputerUseVMInfoContext(context.Background(), ref)
}

func (a *App) resolveComputerUseVMInfoContext(ctx context.Context, ref string) (driver.VMInfo, error) {
	ref = strings.TrimSpace(ref)
	driverID := ""
	if parsed, ok := driver.ParseVMRef(ref); ok {
		driverID, ref = parsed.DriverID, parsed.Name
	}
	vm, err := a.resolveVMInfoContext(ctx, driverID, ref)
	if t := vmuse.TraceFromContext(ctx); err == nil && t != nil {
		t.BindVM(vm.Ref().Key())
	}
	return vm, err
}
