package app

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/macos/startprep"
	"github.com/Nwflower/reims-go/internal/networkmsg"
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
	c, err := a.client()
	if err != nil {
		return nil, err
	}
	vm, err := c.Show(a.baseCtx(), name)
	if err != nil {
		return nil, err
	}
	return reims.ExtraDevices(vm.ExtraArgs)
}

func (a *App) ChangeVMExtraDevice(name, action, value string) ([]reims.ExtraDevice, error) {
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
		a.emitStateChanged()
	}
	return devices, err
}

func (a *App) GetVMUSB(name string) (reims.USBStatus, error) {
	c, err := a.client()
	if err != nil {
		return reims.USBStatus{}, err
	}
	ctx, cancel := context.WithTimeout(a.baseCtx(), 10*time.Second)
	defer cancel()
	return c.ListUSB(ctx, name)
}

func (a *App) SetVMUSB(name, id string, selected bool) (reims.USBStatus, error) {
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
	a.emitStateChanged()
	return status, err
}

func (a *App) getVMDetail(name string, epoch uint64) (reims.VMDetail, error) {
	// This adapter only serves the built-in macOS driver, so resolve within it:
	// a same-named VM in another driver must not make the lookup ambiguous.
	sampledAt := time.Now()
	vm, err := a.GetVMInfo(driver.BuiltinReimsMacOSDriverID, name)
	if err != nil {
		return reims.VMDetail{}, err
	}
	raw, err := json.Marshal(vm.DriverData)
	if err != nil {
		return reims.VMDetail{}, err
	}
	var d reims.VMDetail
	if err := json.Unmarshal(raw, &d); err != nil {
		return reims.VMDetail{}, err
	}
	d.Name, d.Directory, d.State = vm.Name, vm.Directory, vm.State
	d.RecoveryMode = isRecoveryModeActive(d)
	a.populateGuestToolsDetail(&d, epoch)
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

func (a *App) macOSAspectLockResolution(name string) (string, error) {
	c, err := a.client()
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(a.baseCtx(), 10*time.Second)
	defer cancel()
	detail, err := c.Show(ctx, name)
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
