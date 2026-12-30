package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/service/vmuse"
)

const computerUseOwnershipFile = ".reims-go-computer-use"

type computerUseOwnership struct {
	Version  int    `json:"version"`
	PluginID string `json:"plugin_id"`
	VMKey    string `json:"vm_key"`
	// SourceVM is the driver-qualified key of the VM the clone was taken from.
	// A clone has no vm settings of its own (login password, SSH user), so
	// secret and username lookups fall back to the source while it is still
	// authorized. Older markers omit it and simply have no fallback.
	SourceVM string `json:"source_vm,omitempty"`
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
	vm, err := a.resolveAuthorizedComputerUseVMInfo(ctx, mgr, pluginID, ref)
	if err != nil {
		if strings.Contains(err.Error(), "not_authorized") {
			a.abortAgentSessionForVMRef(mgr, pluginID, ref, "permission_denied", false)
		}
		return driver.VMInfo{}, consoleRoute{}, err
	}
	// A plugin that stopped calling mid-hold must not leave a key down.
	route, err := a.resolveConsoleRoute(vm)
	if err != nil {
		return driver.VMInfo{}, consoleRoute{}, err
	}
	snapshot := vmuse.StartSpan(ctx, vmuse.HostSnapshot)
	scan := readSnapshot(a, ctx)
	snapshot.End()
	current, ok := scan.Lookup(vm.DriverID, vm.Name)
	if !ok || current.State != "running" {
		// A powered-off guest holds nothing, so the record is dropped rather
		// than retried: a later release could lift a key the user is pressing.
		a.forgetHeld(pluginID, vm.Ref().Key())
		return driver.VMInfo{}, consoleRoute{}, a.computerUseHostError("vm_not_running", "err.computer_use.vm_not_running", i18n.Vars{"name": vm.Name})
	}
	if route.kind == consoleRouteQMP && (current.PID == nil || *current.PID <= 0) {
		a.forgetHeld(pluginID, vm.Ref().Key())
		return driver.VMInfo{}, consoleRoute{}, a.computerUseHostError("vm_not_running", "err.computer_use.vm_not_running", i18n.Vars{"name": vm.Name})
	}
	livePID := uint32(0)
	if current.PID != nil && *current.PID > 0 {
		livePID = uint32(*current.PID)
		a.bindAgentSessionPID(vm.Ref().Key(), livePID, scan.Observation)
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
			a.bindAgentSessionPID(vm.Ref().Key(), livePID, scan.Observation)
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
	return a.computerUseVMAccessPolicy(mgr, pluginID, vmKey, &vm) || a.computerUseOwned(pluginID, vmKey) || a.hasEphemeralVMAccess(pluginID, vmKey)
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

func writeComputerUseOwnership(vmDir, pluginID, vmKey, sourceVM string) error {
	vmDir = strings.TrimSpace(vmDir)
	pluginID = strings.TrimSpace(pluginID)
	vmKey = strings.TrimSpace(vmKey)
	sourceVM = strings.TrimSpace(sourceVM)
	if vmDir == "" || pluginID == "" || vmKey == "" {
		return errors.New("temporary VM ownership metadata is incomplete")
	}
	data, err := json.Marshal(computerUseOwnership{Version: 1, PluginID: pluginID, VMKey: vmKey, SourceVM: sourceVM})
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

// readComputerUseOwnership reads the marker the host wrote when it cloned a VM
// for a plugin. The marker, not the VM name, is what makes a VM a plugin's
// temporary clone, so a plugin may name its clones freely.
func readComputerUseOwnership(vm driver.VMInfo) (computerUseOwnership, bool) {
	if vm.Directory == "" {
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
		marker, ok := readComputerUseOwnership(vm)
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

func persistComputerUseOwnership(vm driver.VMInfo, pluginID, vmKey, sourceVM string) error {
	if vm.Directory == "" {
		return errors.New("temporary clone directory is unavailable")
	}
	if err := writeComputerUseOwnership(vm.Directory, pluginID, vmKey, sourceVM); err != nil {
		return err
	}
	marker, ok := readComputerUseOwnership(vm)
	if !ok || marker.PluginID != pluginID || marker.SourceVM != strings.TrimSpace(sourceVM) {
		return errors.New("temporary VM ownership marker could not be verified")
	}
	return nil
}

func (a *App) syncComputerUseOwnership(vms []driver.VMListItem) {
	for _, item := range vms {
		vm := driver.VMInfo{Name: item.Name, DriverID: item.DriverID, Directory: item.Dir}
		if vm.Directory == "" {
			continue
		}
		marker, ok := readComputerUseOwnership(vm)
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
	marker, ok := readComputerUseOwnership(vm)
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
	username := a.getVMSSHUser(vmuse.Background(ctx), vm.DriverID, vm.Name)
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
