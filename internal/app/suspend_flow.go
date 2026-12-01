package app

import (
	"fmt"
	"os"
	"time"

	"github.com/Nwflower/reims-go/internal/driver/reims"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
	"github.com/Nwflower/reims-go/internal/qmp"
	"github.com/Nwflower/reims-go/internal/vmstart"
	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

func enrichVMListStates(vms []reims.VMListItem) {
	for i := range vms {
		if vms[i].State == "stopped" && reims.HasSuspendState(vms[i].Dir) {
			vms[i].State = "suspended"
		}
	}
}

func (a *App) populateSuspendDetail(d *reims.VMDetail) {
	if d != nil && d.State == "stopped" && reims.HasSuspendState(d.Directory) {
		d.State = "suspended"
		if info, err := reims.ReadSuspendInfo(d.Directory); err == nil {
			d.SuspendInfo = info
		}
	}
}

func (a *App) isVMSuspended(d reims.VMDetail) bool {
	return d.State == "suspended" || (d.State == "stopped" && reims.HasSuspendState(d.Directory))
}

// SuspendVM saves a VM's running state and closes its QEMU process.
func (a *App) SuspendVM(name string) error {
	a.networkMu.Lock()
	defer a.networkMu.Unlock()
	prep, err := a.prep(name)
	if err != nil {
		return err
	}
	ctx := a.baseCtx()
	d, release, err := vmstart.LockVM(ctx, prep.Client, name)
	if err != nil {
		return err
	}
	defer release()
	end, err := a.beginSuspendTransition(name, "suspending")
	if err != nil {
		return err
	}
	defer end()

	a.mu.Lock()
	mgr, gt := a.pluginMgr, a.guestTools
	a.mu.Unlock()
	event := plugin.VMEventPayload{VMName: name, VMDir: d.Directory, DriverID: builtin.IDDriverReimsMacOS}
	if mgr != nil {
		mgr.Registry().Hooks().DispatchObserve(plugin.EventVMBeforeStop, event)
	}
	lastPct := -1
	info, err := prep.SuspendSnapshot(ctx, d, func(p qmp.MigrateProgress) {
		if p.Total > 0 {
			pct := int(p.Transferred * 100 / p.Total)
			if pct >= lastPct+25 || p.Status == "completed" {
				lastPct = pct
				a.emitLog(name, fmt.Sprintf("Suspend progress: %s (%d%%)", p.Status, pct))
			}
		}
	})
	if err != nil {
		a.emitLog(name, "Suspend error: "+err.Error())
		return err
	}
	a.cancelRebootWatcher(name)
	stopVMMonitor(name)
	if gt != nil {
		gt.UnregisterVM(name)
	}
	if mgr != nil {
		mgr.Registry().Hooks().DispatchObserve(plugin.EventVMAfterStop, event)
	}
	a.emitLog(name, fmt.Sprintf("Suspended %s (%.2f GiB saved)", name, float64(info.VMStateSize)/float64(1<<30)))
	return nil
}

// ResumeVM restores a suspended VM with its original media and devices.
func (a *App) ResumeVM(name string) error {
	a.networkMu.Lock()
	defer a.networkMu.Unlock()
	prep, err := a.prep(name)
	if err != nil {
		return err
	}
	d, release, err := vmstart.LockVM(a.baseCtx(), prep.Client, name)
	if err != nil {
		return err
	}
	defer release()
	return a.resumeLocked(prep, d)
}

func (a *App) resumeLocked(prep *vmstart.Prep, d reims.VMDetail) error {
	if err := a.restoreVMNetworkChannels(prep.Client, d); err != nil {
		return err
	}
	name := d.Name
	end, err := a.beginSuspendTransition(name, "resuming")
	if err != nil {
		return err
	}
	defer end()

	a.mu.Lock()
	root, tmpDir, mgr := a.cfg.DataRoot, a.cfg.TempDir(), a.pluginMgr
	a.mu.Unlock()
	rep := host.Inspect(root)
	var qmpAddr string
	if d.State == "stopped" && reims.HasSuspendState(d.Directory) && rep.NeedsColdRebootWorkaround {
		sockPath := qmp.RebootSocketPath(d.Directory, tmpDir, name)
		if qmp.HasWin10RebootUnixArgs(d.ExtraArgs, sockPath) {
			a.cancelRebootWatcher(name)
			if err := os.Remove(sockPath); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("remove stale reboot socket: %w", err)
			}
			qmpAddr = "unix:" + sockPath
		}
	}
	if prep.Runtime.Manifest.HasCapability("win32-unicode-input") {
		prep.Client.Env = append(prep.Client.Env, a.inputBridgeEnv(name, d.Directory)...)
	}
	if prep.Runtime.Manifest.HasCapability("display-fixed-mode") &&
		host.ShouldUseFixedGuestMode(d.Borderless, d.Resolution, rep.PrimaryDisplay) {
		prep.Client.Env = append(prep.Client.Env, "REIMS_VGPU_WINDOW_FIXED_MODE=1")
	}

	startAt := time.Now()
	out := vmstart.LineWriter(func(line string) { a.emitLog(name, line) })
	if err := prep.ResumeSnapshot(a.baseCtx(), d, rep, out, out); err != nil {
		a.emitLog(name, "Resume error: "+err.Error())
		return err
	}
	if mgr != nil {
		mgr.Registry().Hooks().DispatchObserve(plugin.EventVMAfterStart, plugin.VMEventPayload{
			VMName: name, VMDir: d.Directory, DriverID: builtin.IDDriverReimsMacOS, QMPAddr: qmpAddr,
		})
	} else if qmpAddr != "" {
		a.watchWin10ColdReboot(name, qmpAddr)
	}
	a.startVMMonitor(name, d, startAt)
	a.emitLog(name, fmt.Sprintf("Resumed %s in %.1fs", name, time.Since(startAt).Seconds()))
	return nil
}

// DiscardSuspend deletes a stopped VM's saved execution state.
func (a *App) DiscardSuspend(name string) error {
	c, err := a.client()
	if err != nil {
		return err
	}
	d, release, err := vmstart.LockVM(a.baseCtx(), c, name)
	if err != nil {
		return err
	}
	defer release()
	if err := vmstart.DiscardSnapshot(a.locale(), d); err != nil {
		return err
	}
	a.emitLog(name, "Discarded suspend state for "+name)
	a.wakePoll()
	a.emitStateChanged()
	return nil
}

func (a *App) beginSuspendTransition(name, state string) (func(), error) {
	a.mu.Lock()
	loc := a.cfg.Locale
	if a.transitions[name] != "" {
		a.mu.Unlock()
		return nil, i18n.NewCodedError(loc, "E_SUSPEND_BUSY", "err.suspend.busy", i18n.Vars{"name": name}, nil)
	}
	a.transitions[name] = state
	a.mu.Unlock()
	a.emitStateChanged()
	return func() {
		a.mu.Lock()
		delete(a.transitions, name)
		a.mu.Unlock()
		a.wakePoll()
		a.emitStateChanged()
	}, nil
}

func (a *App) emitStateChanged() {
	if a.ctx != nil {
		wailsRuntime.EventsEmit(a.ctx, "reims:state-changed", true)
	}
}
