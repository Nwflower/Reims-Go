package agent

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/plugin"
	vmsvc "github.com/Nwflower/reims-go/internal/service/vm"
	"github.com/Nwflower/reims-go/internal/service/vmuse"
)

type Lookup struct {
	Root    *vmuse.Root
	Scan    vmsvc.Scan
	Fresh   bool
	Scope   func(string) vmuse.Scope
	Current func(*driver.VMListItem) bool
	Resolve func(context.Context, string, string) (driver.VMInfo, error)
}

func (l Lookup) Info(ctx context.Context, ref string) (vm driver.VMInfo, b vmuse.Binding, err error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return vm, b, errors.New("VM reference is required")
	}
	cache := &l.Root.Metadata
	parsed, qualified := driver.ParseVMRef(ref)
	if !qualified && l.Fresh && l.Scan.Err == nil {
		parsed, qualified = driver.ParseVMRef(cache.Canonical(ref, l.Scan.Rows, l.Scan.Order))
	}
	id, name := "", ref
	if qualified {
		id, name = parsed.DriverID, parsed.Name
	}
	defer func() {
		if err == nil && (!l.Current(nil) || ctx.Err() != nil) {
			err = context.Canceled
		}
		if t := vmuse.TraceFromContext(ctx); err == nil && t != nil {
			t.BindVM(vm.Ref().Key())
		}
	}()
	row, found := l.Scan.Lookup(id, name)
	// Only this driver's vm.toml and live inventory constitute a known
	// configuration/phase contract. Other drivers retain authoritative Show.
	if !qualified || id != driver.BuiltinReimsMacOSDriverID || !found || row.RunningPID() == 0 || row.Dir == "" || !knownPhase(row.Phase) {
		vm, err = l.Resolve(ctx, id, name)
		return
	}
	scope := l.Scope(row.Dir)
	current := func() bool { return l.Current(&row) && l.Scope(row.Dir) == scope }
	vm, b, err = vmuse.Resolve(ctx, cache, parsed.Key(), row, scope, current, func() (driver.VMInfo, error) {
		info, e := l.Resolve(ctx, id, name)
		if e != nil {
			return info, e
		}
		if info.Ref() != parsed || info.Directory != row.Dir || info.PID != nil && *info.PID != row.RunningPID() || info.State != "running" || !knownPhase(info.Phase) || info.Phase != row.Phase {
			return info, errors.New("VM detail and inventory disagree")
		}
		if info.PID == nil {
			if e := l.confirmPID(ctx, row); e != nil {
				return info, e
			}
		}
		info.State, info.Phase, info.PID, info.Ready, info.Endpoints = "", "", nil, nil, nil
		return info, nil
	})
	if err != nil {
		return
	}

	vm.State, vm.PID, vm.Headless, vm.Phase, vm.Ready = row.State, row.PID, row.Headless, row.Phase, row.Ready
	vm.Endpoints = slices.Clone(row.Endpoints)
	if len(vm.Endpoints) == 0 {
		driver.SyncSSHEndpoint(&vm)
	}
	return
}

func knownPhase(phase string) bool {
	return phase == driver.PhaseNormal || phase == driver.PhaseInstaller || phase == driver.PhaseRecovery
}

// A driver with no phase facility retains legacy behavior. An explicit
// unknown phase or a failing reporter never implies normal operation.
func StrictPhase(ctx context.Context, d driver.Driver, vm driver.VMInfo) (driver.VMInfo, error) {
	if vm.Phase == "" {
		if reporter, ok := d.(driver.PhaseReporter); ok {
			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			phase, err := reporter.Phase(ctx, vm.Name)
			var rpc *plugin.RPCError
			if err != nil {
				if vm.DriverID != driver.BuiltinStambhaDriverID && errors.As(err, &rpc) && rpc.Code == plugin.RPCMethodNotFound {
					return vm, nil
				}
				return vm, err
			}
			vm.Phase = phase
		} else if vm.DriverID != driver.BuiltinStambhaDriverID && vm.DriverID != driver.BuiltinReimsMacOSDriverID {
			return vm, nil
		}
	}
	if !knownPhase(vm.Phase) {
		return vm, errors.New("unknown guest phase")
	}
	return vm, nil
}

// CheckPermissions repeats the broker's declaration and approval checks
// against one fresh snapshot, without consuming extra rate tokens.
func CheckPermissions(mgr *plugin.Manager, id string, perms []string) error {
	info, err := mgr.Broker().CheckActive(id)
	if err != nil {
		return err
	}
	for _, perm := range perms {
		declared := false
		for _, p := range info.Permissions {
			if p.Name == perm {
				declared = true
				break
			}
		}
		if !declared || plugin.ClassifyPermission(perm) == plugin.PermForbidden || plugin.ClassifyPermission(perm) == plugin.PermHigh && info.Source != plugin.SourceBuiltin && info.Source != plugin.SourceBundled && !slices.Contains(info.ApprovedPermissions, perm) {
			return errors.New("permission_denied: console permission revoked: " + perm)
		}
	}
	return nil
}

// Show may omit the PID. Query the driver inventory again between OS
// identity samples, never certify ownership with an earlier poll.
func (l Lookup) confirmPID(ctx context.Context, row driver.VMListItem) error {
	if l.Scan.Key.Service == nil {
		return errors.New("cannot verify VM process")
	}
	rows, err := vmsvc.Recheck(ctx, l.Scan.Key)
	if err != nil {
		return err
	}
	for _, fresh := range rows {
		if fresh.DriverID == row.DriverID && fresh.Name == row.Name && fresh.Dir == row.Dir && fresh.RunningPID() == row.RunningPID() && row.RunningPID() > 0 && l.Current(&row) {
			return nil
		}
	}
	return errors.New("VM process owner changed")
}

func (l Lookup) Bind(ctx context.Context, row driver.VMListItem, vm driver.VMInfo) (vmuse.Binding, error) {
	if vm.State != "running" || vm.PID != nil && *vm.PID != row.RunningPID() {
		return vmuse.Binding{}, errors.New("VM detail and inventory disagree")
	}
	b, err := vmuse.BindLive(row, l.Scope(row.Dir))
	if err == nil {
		err = l.confirmPID(ctx, row)
	}
	if err == nil {
		err = b.Check(row, l.Scope(row.Dir))
	}
	if err != nil {
		return vmuse.Binding{}, err
	}
	return b, nil
}

// Inventory allows a recent snapshot for qualified references only. A bare
// name needs a fresh cross-driver view before the router can be skipped.
func Inventory(ctx context.Context, ref string, snapshot func() vmsvc.Scan, observe func() (vmsvc.Observation, error)) (vmsvc.Scan, bool) {
	defer vmuse.StartSpan(ctx, vmuse.HostSnapshot).End()
	if _, ok := driver.ParseVMRef(strings.TrimSpace(ref)); ok {
		return snapshot(), false
	}
	var scan vmsvc.Scan
	scan.Observation, scan.Err = observe()
	if scan.Err == nil {
		scan.Rows, scan.Err = vmsvc.Recheck(ctx, scan.Key)
	}
	return scan, true
}
