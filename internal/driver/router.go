package driver

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/plugin"
)

// HostedReportMaxAge is how long a pushed state can supplement a bare list
// entry before the host asks for details with `driver/show`.
const HostedReportMaxAge = 15 * time.Second

// Router aggregates active guest drivers from the plugin Registry and routes
// VM operations by ownership (§5.3).
type Router struct {
	reg         *plugin.Registry
	dataRootDir func() string // DataRoot for statically declared guest VM roots
	inventories []VMInventory
	states      *StateTable
}

// SetStateTable attaches the table of driver-reported VM states that
// ListAllVMs and ResolveRef merge into what drivers return.
func (rt *Router) SetStateTable(t *StateTable) {
	if rt != nil {
		rt.states = t
	}
}

// StateTable returns the attached reported-state table, if any.
func (rt *Router) StateTable() *StateTable {
	if rt == nil {
		return nil
	}
	return rt.states
}

// VMInventory exposes persisted registrations without invoking a guest driver.
type VMInventory struct {
	DriverID string
	List     func(dataRoot string) ([]VMInfo, error)
}

// NewRouter discovers unavailable VMs through driver inventories
// or through ownership markers in declared roots.
func NewRouter(reg *plugin.Registry, dataRootDir func() string, inventories ...VMInventory) *Router {
	return &Router{reg: reg, dataRootDir: dataRootDir, inventories: inventories}
}

func (rt *Router) vmRoots() []string {
	var roots []string
	seen := map[string]bool{}
	add := func(root string) {
		if strings.TrimSpace(root) == "" {
			return
		}
		root = filepath.Clean(root)
		key := strings.ToLower(root)
		if !seen[key] {
			seen[key] = true
			roots = append(roots, root)
		}
	}
	if rt != nil && rt.reg != nil && rt.dataRootDir != nil {
		if base := rt.dataRootDir(); base != "" {
			for _, declarations := range rt.reg.DeclaredVMRoots() {
				for _, rel := range declarations {
					add(filepath.Join(base, filepath.FromSlash(rel)))
				}
			}
		}
	}
	return roots
}

// Drivers returns all active Guest Drivers sorted with builtin first.
func (rt *Router) Drivers() []Driver {
	if rt == nil || rt.reg == nil {
		return nil
	}
	raw := rt.reg.GuestDrivers()
	var out []Driver
	for _, v := range raw {
		if d, ok := v.(Driver); ok && d != nil {
			out = append(out, d)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		bi := out[i].ID() == BuiltinReimsMacOSDriverID
		bj := out[j].ID() == BuiltinReimsMacOSDriverID
		if bi != bj {
			return bi
		}
		return out[i].ID() < out[j].ID()
	})
	return out
}

// Summaries returns DriverSummary metadata for every active driver.
func (rt *Router) Summaries() []DriverSummary {
	drvs := rt.Drivers()
	out := make([]DriverSummary, 0, len(drvs))
	for _, d := range drvs {
		builtin := d.ID() == BuiltinReimsMacOSDriverID || d.ID() == BuiltinStambhaDriverID || d.ID() == BuiltinFyRunArm64DriverID
		filePickerAllowed := builtin
		if !filePickerAllowed && rt != nil && rt.reg != nil {
			if trust, ok := rt.reg.GuestDriverTrust(d.ID()); ok {
				filePickerAllowed = trust == plugin.TrustOfficial || trust == plugin.TrustVerified
			}
		}
		s := DriverSummary{
			ID:                d.ID(),
			Name:              d.DisplayName(),
			RuntimeKind:       d.RuntimeKind(),
			RuntimeAPIRange:   d.RuntimeAPIRange(),
			Capabilities:      d.Capabilities(),
			CreateSchema:      d.CreateSchema(),
			SettingsSchema:    d.SettingsSchema(),
			Builtin:           builtin,
			FilePickerAllowed: filePickerAllowed,
		}
		if md, ok := d.(DriverMetadata); ok {
			s.ConsoleEndpoint, s.PasteCombo, s.Keymap = md.ConsoleEndpoint(), md.PasteCombo(), md.Keymap()
		}
		out = append(out, s)
	}
	return out
}

// DriverByID returns the active driver for id, or an error if unavailable.
func (rt *Router) DriverByID(id string) (Driver, error) {
	if strings.TrimSpace(id) == "" {
		id = BuiltinReimsMacOSDriverID
	}
	id = CanonicalDriverID(id)
	if rt == nil || rt.reg == nil {
		return nil, fmt.Errorf("driver %q unavailable: registry not initialized", id)
	}
	raw, ok := rt.reg.GuestDriver(id)
	if !ok {
		return nil, fmt.Errorf("driver %q is unavailable or disabled", id)
	}
	d, ok := raw.(Driver)
	if !ok || d == nil {
		return nil, fmt.Errorf("registered driver %q does not implement Driver", id)
	}
	return d, nil
}

// ListAllVMs merges VM listings from all active drivers and appends any VM
// under declared VM roots whose owning driver is currently unavailable.
func (rt *Router) ListAllVMs(ctx context.Context) ([]VMInfo, error) {
	seen := make(map[string]bool)
	var out []VMInfo
	var errs []error
	for _, d := range rt.Drivers() {
		fetchedAt := time.Now()
		vms, err := d.List(ctx)
		if err != nil {
			errs = append(errs, fmt.Errorf("list VMs for driver %q: %w", d.ID(), err))
		}
		for _, vm := range vms {
			vm.DriverID = d.ID()
			key := foldedRefKey(vm.DriverID, vm.Name)
			if seen[key] {
				continue
			}
			if len(vm.Capabilities) == 0 {
				vm.Capabilities = d.Capabilities()
			}
			// A full list row avoids a second lookup. Still merge any reports
			// pushed during List without advancing their timestamps.
			if IsHosted(vm.Capabilities) && !vm.ListIncludesSession && rt.states != nil && rt.states.NeedsFallback(vm.Ref(), HostedReportMaxAge, time.Now()) {
				if full, showErr := d.Show(ctx, vm.Name); showErr == nil {
					full.DriverID = d.ID()
					if len(full.Capabilities) == 0 {
						full.Capabilities = vm.Capabilities
					}
					vm = full
				}
			}
			vm.ListIncludesSession = false
			rt.states.Merge(&vm, fetchedAt)
			seen[key] = true
			out = append(out, vm)
		}
	}

	unavailable, err := rt.listUnavailableVMs("")
	out = append(out, unavailable...)
	errs = append(errs, err)

	sort.Slice(out, func(i, j int) bool {
		ni, nj := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if ni != nj {
			return ni < nj
		}
		return out[i].DriverID < out[j].DriverID
	})
	return out, errors.Join(errs...)
}

func (rt *Router) listUnavailableVMs(driverID string) ([]VMInfo, error) {
	var out []VMInfo
	var errs []error
	inventoried := make(map[string]bool)
	seen := make(map[string]bool)
	add := func(vm VMInfo) {
		key := foldedRefKey(vm.DriverID, vm.Name)
		if !seen[key] {
			vm.State, vm.DriverUnavailable = "driver_unavailable", true
			out = append(out, vm)
			seen[key] = true
		}
	}
	if rt.dataRootDir != nil {
		for _, inventory := range rt.inventories {
			id := CanonicalDriverID(inventory.DriverID)
			if _, active := rt.reg.GuestDriver(id); active || (driverID != "" && driverID != id) {
				continue
			}
			vms, err := inventory.List(rt.dataRootDir())
			if err != nil {
				errs = append(errs, fmt.Errorf("read VM registrations for driver %q: %w", id, err))
				continue
			}
			inventoried[id] = true
			for _, vm := range vms {
				vm.DriverID = id
				add(vm)
			}
		}
	}
	for _, root := range rt.vmRoots() {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			vmDir := filepath.Join(root, e.Name())
			if _, err := os.Stat(filepath.Join(vmDir, OwnerMarkerFile)); err != nil {
				continue
			}
			owner := ReadOwnerDriver(vmDir)
			if _, active := rt.reg.GuestDriver(owner); active || inventoried[owner] || (driverID != "" && owner != driverID) {
				continue
			}
			add(VMInfo{Name: e.Name(), DriverID: owner, Directory: vmDir})
		}
	}
	return out, errors.Join(errs...)
}

// ResolveVM resolves a bare name only when exactly one driver owns it.
func (rt *Router) ResolveVM(ctx context.Context, vmName string) (Driver, VMInfo, error) {
	return rt.resolveName(ctx, vmName, false)
}

// ResolveVMForDelete is ResolveRefForDelete for a VM known only by name.
func (rt *Router) ResolveVMForDelete(ctx context.Context, vmName string) (Driver, VMInfo, error) {
	return rt.resolveName(ctx, vmName, true)
}

// resolveName finds the owning driver, then loads the same details as
// resolveRef. List entries alone lack settings such as the SSH port.
func (rt *Router) resolveName(ctx context.Context, vmName string, deleting bool) (Driver, VMInfo, error) {
	vms, err := rt.ListAllVMs(ctx)
	if err != nil {
		return nil, VMInfo{}, err
	}
	var matches []VMInfo
	for _, vm := range vms {
		if strings.EqualFold(vm.Name, vmName) {
			matches = append(matches, vm)
		}
	}
	if len(matches) == 0 {
		return nil, VMInfo{}, fmt.Errorf("VM %q not found in any active driver", vmName)
	}
	if len(matches) > 1 {
		ids := make([]string, 0, len(matches))
		for _, vm := range matches {
			ids = append(ids, vm.DriverID)
		}
		sort.Strings(ids)
		return nil, VMInfo{}, &AmbiguousVMError{Name: vmName, DriverIDs: ids}
	}
	vm := matches[0]
	if vm.DriverUnavailable {
		return nil, vm, fmt.Errorf("VM %q requires driver %q which is currently unavailable", vmName, vm.DriverID)
	}
	return rt.resolveRef(ctx, vm.Ref(), deleting)
}

// ResolveRef resolves a VM within an explicit owning driver.
func (rt *Router) ResolveRef(ctx context.Context, ref VMRef) (Driver, VMInfo, error) {
	return rt.resolveRef(ctx, ref, false)
}

// ResolveRefForDelete can resolve by inventory when a driver cannot load a
// VM's settings. The driver still decides whether deletion is allowed.
func (rt *Router) ResolveRefForDelete(ctx context.Context, ref VMRef) (Driver, VMInfo, error) {
	return rt.resolveRef(ctx, ref, true)
}

func (rt *Router) resolveRef(ctx context.Context, ref VMRef, deleting bool) (Driver, VMInfo, error) {
	ref = NewVMRef(ref.DriverID, ref.Name)
	d, err := rt.DriverByID(ref.DriverID)
	if err == nil {
		fetchedAt := time.Now()
		vm, showErr := d.Show(ctx, ref.Name)
		if showErr != nil {
			if deleting {
				list, err := d.List(ctx)
				if err == nil {
					item, found, err := matchDeletionVM(list, ref)
					if err != nil || found {
						return d, item, err
					}
				}
			}
			return nil, VMInfo{}, showErr
		}
		vm.DriverID = d.ID()
		if len(vm.Capabilities) == 0 {
			vm.Capabilities = d.Capabilities()
		}
		rt.states.Merge(&vm, fetchedAt)
		return d, vm, nil
	}
	unavailable, inventoryErr := rt.listUnavailableVMs(ref.DriverID)
	for _, vm := range unavailable {
		if strings.EqualFold(vm.Name, ref.Name) {
			return nil, vm, err
		}
	}
	return nil, VMInfo{}, errors.Join(err, inventoryErr)
}

func matchDeletionVM(list []VMInfo, ref VMRef) (VMInfo, bool, error) {
	var vm VMInfo
	matches := 0
	for _, item := range list {
		item.DriverID = ref.DriverID
		if item.Name == ref.Name {
			return item, true, nil
		}
		if strings.EqualFold(item.Name, ref.Name) {
			vm = item
			matches++
		}
	}
	if matches > 1 {
		return VMInfo{}, false, fmt.Errorf("VM name %q matches multiple VMs in driver %q; use the registered spelling", ref.Name, ref.DriverID)
	}
	return vm, matches == 1, nil
}

// PluginInUseChecker reports a plugin as in use while a guest driver it
// declares (or registers under its own ID) owns any VM. It blocks removal.
func (rt *Router) PluginInUseChecker() plugin.InUseChecker {
	return rt.pluginChecker(rt.CheckDriverInUse)
}

// PluginBusyChecker reports a plugin as busy while a VM of one of its guest
// drivers is not stopped. It blocks disabling.
func (rt *Router) PluginBusyChecker() plugin.InUseChecker {
	return rt.pluginChecker(rt.CheckDriverRunning)
}

// pluginChecker must not call Registry.Info/List: both invoke the in-use
// checker, which recursed until the goroutine stack overflowed.
func (rt *Router) pluginChecker(check func(context.Context, string) (bool, string, error)) plugin.InUseChecker {
	return func(pluginID string) (bool, string, error) {
		seen := map[string]bool{}
		for _, did := range append([]string{pluginID}, rt.reg.DeclaredDriverIDs(pluginID)...) {
			if did == "" || seen[did] {
				continue
			}
			seen[did] = true
			if hit, reason, err := check(context.Background(), did); err != nil || hit {
				return hit, reason, err
			}
		}
		return false, "", nil
	}
}

// vmIdle reports states in which a driver can go away without orphaning a
// live VM process. A suspended VM has no process: its saved state stays in
// the VM folder and resumes once the driver is back. Anything else (running,
// starting, stopping, paused or an unknown state) counts as live.
func vmIdle(state string) bool {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "stopped", "suspended", "broken", "driver_unavailable":
		return true
	}
	return false
}

// CheckDriverRunning returns true if a VM of driverID is not stopped
// (fail-closed on list error). A driver that is not active runs nothing.
func (rt *Router) CheckDriverRunning(ctx context.Context, driverID string) (bool, string, error) {
	if rt == nil || rt.reg == nil {
		return false, "", errors.New("driver router not initialized")
	}
	raw, ok := rt.reg.GuestDriver(driverID)
	if !ok {
		return false, "", nil
	}
	d, ok := raw.(Driver)
	if !ok || d == nil {
		return false, "", nil
	}
	vms, err := d.List(ctx)
	if err != nil {
		return true, "", err
	}
	for _, vm := range vms {
		if !vmIdle(vm.State) {
			return true, fmt.Sprintf("VM %s is %s", vm.Name, vm.State), nil
		}
	}
	return false, "", nil
}

// CheckDriverInUse returns true if any VM belongs to driverID (fail-closed on list error, §4.1).
func (rt *Router) CheckDriverInUse(ctx context.Context, driverID string) (bool, string, error) {
	if rt == nil || rt.reg == nil {
		return false, "", errors.New("driver router not initialized")
	}
	if raw, ok := rt.reg.GuestDriver(driverID); ok {
		if d, ok := raw.(Driver); ok && d != nil {
			vms, err := d.List(ctx)
			if err != nil {
				return true, "", err
			}
			if len(vms) > 0 {
				return true, fmt.Sprintf("%d VM(s) owned by %s", len(vms), driverID), nil
			}
		}
	}
	for _, root := range rt.vmRoots() {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			vmDir := filepath.Join(root, e.Name())
			if _, err := os.Stat(filepath.Join(vmDir, OwnerMarkerFile)); err == nil && ReadOwnerDriver(vmDir) == driverID {
				return true, fmt.Sprintf("VM %s owned by %s", e.Name(), driverID), nil
			}
		}
	}
	return false, "", nil
}
