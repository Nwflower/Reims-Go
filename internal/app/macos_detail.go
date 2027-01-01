package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
	"github.com/Nwflower/reims-go/internal/macos/guest"
	"github.com/Nwflower/reims-go/internal/macos/macosdriver"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/macos/startprep"
	"github.com/Nwflower/reims-go/internal/networkmsg"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

// macOSDetailFromVMInfo is the native UI adapter for the built-in macOS driver.
func macOSDetailFromVMInfo(vm driver.VMInfo) (reims.VMDetail, error) {
	raw, err := json.Marshal(vm.DriverData)
	if err != nil {
		return reims.VMDetail{}, err
	}
	var detail reims.VMDetail
	if err := json.Unmarshal(raw, &detail); err != nil {
		return reims.VMDetail{}, err
	}
	detail.Name, detail.Directory, detail.State = vm.Name, vm.Directory, vm.State
	return detail, nil
}

func (a *App) GetVMDetail(name string) (reims.VMDetail, error) {
	return a.getVMDetail(name, a.vmDeleteEpoch(name))
}

func (a *App) GetVMExtraDevices(name string) ([]reims.ExtraDevice, error) {
	if err := a.requireMacOSEnabled(); err != nil {
		return nil, err
	}
	vm, err := a.nativeMacOSDetail(a.baseCtx(), name)
	if err != nil {
		return nil, err
	}
	return reims.ExtraDevices(vm.ExtraArgs)
}

func (a *App) ChangeVMExtraDevice(name, action, value string) ([]reims.ExtraDevice, error) {
	if a.usesFyRunMacOS() {
		return nil, errors.New("extra QEMU devices are not supported by the FyRun runtime")
	}
	end, err := a.beginVMStart()
	if err != nil {
		return nil, err
	}
	defer end()
	unlock := a.lockVMNetwork(name)
	defer unlock()
	c, err := a.client()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(a.baseCtx(), 30*time.Second)
	defer cancel()
	vm, release, err := startprep.LockMutableVM(ctx, c, name)
	if err != nil {
		return nil, err
	}
	defer release()
	record, err := reims.ReadNetworkRecord(vm.Directory)
	if err != nil {
		return nil, err
	}
	if record.Corrupt || record.Pending {
		return nil, networkmsg.Localize(networkmsg.Error("packet_pending", nil), a.locale())
	}
	devices, err := c.ChangeExtraDevice(ctx, vm, action, value)
	if err == nil {
		a.wakePoll()
		a.emitStateChangedScope("vm")
	}
	return devices, err
}

func withFyRunUSB(a *App, name string, timeout time.Duration, fn func(context.Context, config.Config, string, string) (reims.USBStatus, error)) (reims.USBStatus, error) {
	ctx, cancel := context.WithTimeout(a.baseCtx(), timeout)
	defer cancel()
	vm, err := a.nativeMacOSDetail(ctx, name)
	if err != nil {
		return reims.USBStatus{}, err
	}
	cfg := a.runtimeConfig()
	active, err := macOSRuntime(&cfg)
	if err != nil {
		return reims.USBStatus{}, err
	}
	return fn(ctx, cfg, active.ControlPath(), vm.Directory)
}

func (a *App) GetVMUSB(name string) (reims.USBStatus, error) {
	if a.usesFyRunMacOS() {
		return withFyRunUSB(a, name, 10*time.Second, func(ctx context.Context, _ config.Config, ctl, dir string) (reims.USBStatus, error) {
			return macosdriver.ListFyRunUSB(ctx, ctl, dir)
		})
	}
	c, err := a.client()
	if err != nil {
		return reims.USBStatus{}, err
	}
	ctx, cancel := context.WithTimeout(a.baseCtx(), 10*time.Second)
	defer cancel()
	return c.ListUSB(ctx, name)
}

func (a *App) SetVMUSB(name, id string, selected bool) (reims.USBStatus, error) {
	if a.usesFyRunMacOS() {
		releaseStart, err := a.beginVMStart()
		if err != nil {
			return reims.USBStatus{}, err
		}
		defer releaseStart()
		status, err := withFyRunUSB(a, name, 30*time.Second, func(ctx context.Context, cfg config.Config, ctl, dir string) (reims.USBStatus, error) {
			return macosdriver.SetFyRunUSB(ctx, cfg.DataRoot, ctl, dir, id, selected)
		})
		if errors.Is(err, macosdriver.ErrFyRunVMRunning) {
			return reims.USBStatus{}, errors.New(i18n.T(a.locale(), "devices.stop"))
		}
		a.wakePoll()
		a.emitStateChangedScope("vm")
		return status, err
	}
	releaseStart, err := a.beginVMStart()
	if err != nil {
		return reims.USBStatus{}, err
	}
	defer releaseStart()
	c, err := a.client()
	if err != nil {
		return reims.USBStatus{}, err
	}
	ctx, cancel := context.WithTimeout(a.baseCtx(), 30*time.Second)
	defer cancel()
	_, release, err := startprep.LockMutableVM(ctx, c, name)
	if err != nil {
		return reims.USBStatus{}, err
	}
	defer release()
	status, err := c.SetUSB(ctx, name, id, selected)
	a.wakePoll()
	a.emitStateChangedScope("vm")
	return status, err
}

func (a *App) getVMDetail(name string, epoch uint64) (reims.VMDetail, error) {
	// This adapter only serves the built-in macOS driver, so resolve within it:
	// a same-named VM in another driver must not make the lookup ambiguous.
	root := captureGuestRoot(a)
	sampledAt := time.Now()
	vm, err := a.GetVMInfo(driver.BuiltinReimsMacOSDriverID, name)
	if err != nil {
		return reims.VMDetail{}, err
	}
	d, err := macOSDetailFromVMInfo(vm)
	if err != nil {
		return reims.VMDetail{}, err
	}
	d.RecoveryMode = isRecoveryModeActive(d)
	a.populateGuestToolsDetail(root, &d, epoch)
	a.populateGuestLangDetail(&d)
	populateSuspendDetail(&d)
	populateNestedVirtDetail(&d)
	pid := 0
	if vm.PID != nil {
		pid = *vm.PID
	}
	a.populateMacOSDisplaySettings(&d, pid, sampledAt)
	return d, nil
}

func (a *App) populateMacOSDisplaySettings(detail *reims.VMDetail, pid int, sampledAt time.Time) {
	display := vmstart.ReadVMDisplay(detail.Directory)
	detail.AutoResolution = vmstart.SupportsAutoResolution(detail.Graphics) && display.AutoResolution
	detail.LockAspectRatio = vmstart.SupportsAspectLock(detail.Graphics) && display.LockAspectRatio
	a.mu.Lock()
	defer a.mu.Unlock()
	detail.NativeWindowAspectLock = a.nativeAspectLockedLocked(vmKey(detail.Name), detail.Directory, detail.State, pid, sampledAt)
}

func (a *App) usesFyRunMacOS() bool {
	drv := a.driverFor(driver.VMInfo{DriverID: guest.IDDriver})
	return drv == nil && fyRunMacOSHost() || drv != nil && drv.RuntimeKind() == rt.FyRunKind
}

func (a *App) nativeMacOSDetail(ctx context.Context, name string) (reims.VMDetail, error) {
	if a.usesFyRunMacOS() {
		drv := a.driverFor(driver.VMInfo{DriverID: guest.IDDriver})
		if drv == nil {
			drv = macosdriver.NewReimsMacOSDriver(a.runtimeConfig)
		}
		vm, err := drv.Show(ctx, name)
		if err != nil {
			return reims.VMDetail{}, err
		}
		return macOSDetailFromVMInfo(vm)
	}
	c, err := a.client()
	if err != nil {
		return reims.VMDetail{}, err
	}
	return c.Show(ctx, name)
}

func (a *App) macOSAspectLockResolution(name string) (string, error) {
	ctx, cancel := context.WithTimeout(a.baseCtx(), 10*time.Second)
	defer cancel()
	detail, err := a.nativeMacOSDetail(ctx, name)
	if err != nil {
		return "", err
	}
	if detail.State != "running" || !vmstart.SupportsAspectLock(detail.Graphics) {
		return "", nil
	}
	return detail.Resolution, nil
}

// populateNestedVirtDetail reads the VM's nested-virtualization switch, which Reims-Go keeps
// in the VM directory rather than in the configuration reims-ctl manages.
func populateNestedVirtDetail(d *reims.VMDetail) {
	cfg, err := vmstart.ReadVMNestedVirt(d.Directory)
	d.NestedVirtInvalid = err != nil
	d.NestedVirt = cfg.Enabled
}

func populateSuspendDetail(d *reims.VMDetail) {
	if d != nil && d.State == "stopped" && reims.HasSuspendState(d.Directory) {
		d.State = "suspended"
		if info, err := reims.ReadSuspendInfo(d.Directory); err == nil {
			d.SuspendInfo = info
		}
	}
}

// getVMMacOS reads the recorded release from the polled macOS VM directory.
func getVMMacOS(item driver.VMListItem) string {
	if !isMacOSDriverID(item.DriverID) || item.Dir == "" {
		return ""
	}
	return reims.ReadReleaseRecord(item.Dir)
}

// Enrich the already polled directories without resolving names or running
// a show RPC. During migration the cached directories may be moving.
func stateVMs(items []driver.VMListItem, migrating bool) []VMListItem {
	if items == nil {
		return nil
	}
	out := make([]VMListItem, len(items))
	for i, item := range items {
		out[i].VMListItem = item
		if migrating || strings.TrimSpace(item.Dir) == "" {
			continue
		}
		out[i].Note = readVMNote(item.Dir)
		out[i].MacOSVersion = getVMMacOS(item)
	}
	return out
}

func macOSBusy(dir string) bool {
	if dir == "" {
		return false
	}
	st, err := (startprep.MutationGuard{}).Inspect(dir)
	if err != nil || st.Running() || st.Suspended() {
		return true
	}
	manager := fyrun.Manager{}
	if manager.CheckStopped(dir) != nil {
		return true
	}
	snapshot, err := manager.InspectSuspendState(dir)
	return snapshot != nil || err != nil
}

// checkLiveMacOSVMsStopped re-verifies live VM power/suspend state directly
// against the source data folder while holding the final cross-process
// migration locks (after plugins were shut down in Phase 2), covering Reims
// vGPU, FyRun, built-in Stambha, and native Apple VZ inventories.
func (a *App) checkLiveMacOSVMsStopped(ctx context.Context, loc i18n.Locale, cfg *config.Config, prevVMs []driver.VMInfo) error {
	for _, vm := range prevVMs {
		if vm.Directory != "" && (reims.HasSuspendState(vm.Directory) || (vm.DriverID == guest.IDDriver && liveFyRunPID(vm.Directory) > 0)) {
			return i18n.NewCodedError(loc, "E_DATAROOT_BUSY_VMS", "err.dataroot.vm_not_stopped", i18n.Vars{"name": vm.Name}, nil)
		}
	}
	// Check every built-in VM inventory (including native apple-vz) so VMs
	// started directly by CLI between Phase 1 and Phase 3 cannot be relocated
	// while running or in an unverified state.
	for _, inv := range guest.VMInventories() {
		if inv.DriverID == guest.IDDriver && !fyRunMacOSHost() {
			active, err := rt.ResolveActive(cfg)
			if err == nil && active != nil {
				listCtx, cancel := context.WithTimeout(ctx, quitVMTimeout)
				vms, lerr := reims.NewClient(cfg, *active).List(listCtx)
				cancel()
				if lerr != nil {
					return i18n.NewCodedError(loc, "E_DATAROOT_VM_INVENTORY", "err.dataroot.inventory", nil, lerr)
				}
				for _, vm := range vms {
					if vm.State != "stopped" || (vm.PID != nil && *vm.PID > 0) || (vm.Dir != "" && reims.HasSuspendState(vm.Dir)) {
						return i18n.NewCodedError(loc, "E_DATAROOT_BUSY_VMS", "err.dataroot.vm_not_stopped", i18n.Vars{"name": vm.Name}, nil)
					}
				}
				continue
			}
		}
		vms, err := inv.List(cfg.DataRoot)
		if err != nil {
			return i18n.NewCodedError(loc, "E_DATAROOT_VM_INVENTORY", "err.dataroot.inventory", nil, err)
		}
		for _, vm := range vms {
			busy := vm.State != "stopped" || (vm.PID != nil && *vm.PID > 0) || (vm.Directory != "" && reims.HasSuspendState(vm.Directory))
			if inv.DriverID == guest.IDDriver {
				// The registry alone has no power-state column.
				busy = macOSBusy(vm.Directory)
			}
			if busy {
				return i18n.NewCodedError(loc, "E_DATAROOT_BUSY_VMS", "err.dataroot.vm_not_stopped", i18n.Vars{"name": vm.Name}, nil)
			}
		}
	}
	return nil
}
