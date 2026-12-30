package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/qmp"
	vmsvc "github.com/Nwflower/reims-go/internal/service/vm"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

const (
	vmExitWaitTimeout          = 12 * time.Second
	vmMemoryReclaimWaitTimeout = 15 * time.Second
)

// cachedVMPID is the native reims-ctl window/affinity fallback. Those callers
// only have a name, so they must never match a different driver's process.
func (a *App) cachedVMPID(name string) int {
	return a.cachedRunningVMPID(driver.BuiltinReimsMacOSDriverID, name)
}

func (a *App) waitForVMProcessExit(ctx context.Context, pid int, timeout time.Duration) {
	if pid <= 0 || timeout <= 0 {
		return
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	_ = host.WaitProcessExit(waitCtx, uint32(pid), vmsvc.QEMUImage)
}

func (a *App) waitForCommitMemoryReclaim(ctx context.Context, driverID, name, logPrefix string) {
	if ctx.Err() != nil {
		return
	}
	svc, err := a.requireLifecycleService()
	if err != nil {
		return
	}
	_, vm, err := svc.Resolve(ctx, driverID, name)
	if err != nil || vm.Memory == "" {
		return
	}
	vmstart.WaitForCommitMemory(ctx, vm.Memory, vmMemoryReclaimWaitTimeout, func(availGB, neededGB float64) {
		a.emitVMLog(name, fmt.Sprintf("%s: waiting for Windows to release VM memory (available %.1f GB, need %.1f GB)...", logPrefix, availGB, neededGB))
	})
}

func (a *App) cancelRebootWatcher(name string) { a.cancelRebootWatcherKey(vmKey(name)) }

func (a *App) cancelRebootWatcherKey(key string) {
	a.mu.Lock()
	if entry, ok := a.vm.rebootWatchers[key]; ok {
		entry.cancel()
		delete(a.vm.rebootWatchers, key)
	}
	a.mu.Unlock()
}

func (a *App) watchWin10ColdReboot(name, qmpAddr string) {
	a.watchWin10ColdRebootWithMode(name, qmpAddr, false)
}

func (a *App) watchWin10ColdRebootWithMode(name, qmpAddr string, headless bool) {
	// QEMU can appear stopped before the watcher receives guest-reset. Pin the
	// folder from registration through the replacement VM's start.
	release, err := config.LockForUse(a.locale())
	if err != nil {
		a.emitVMLog(name, "Win10 WHPX cold-reboot monitor could not start: "+err.Error())
		return
	}
	a.cancelRebootWatcher(name)
	watchCtx, cancel := context.WithCancel(a.baseCtx())
	a.mu.Lock()
	a.vm.nextWatcherID++
	myID := a.vm.nextWatcherID
	a.vm.rebootWatchers[vmKey(name)] = rebootWatcherEntry{id: myID, cancel: cancel}
	a.mu.Unlock()

	go func() {
		defer func() {
			cancel()
			release()
			a.mu.Lock()
			if cur, ok := a.vm.rebootWatchers[vmKey(name)]; ok && cur.id == myID {
				delete(a.vm.rebootWatchers, vmKey(name))
			}
			a.mu.Unlock()
		}()

		reason, err := qmp.WatchShutdownReason(watchCtx, qmpAddr)
		if err != nil {
			if watchCtx.Err() == nil {
				a.emitVMLog(name, "Win10 WHPX cold-reboot monitor disconnected: "+err.Error())
			}
			return
		}
		if reason != "guest-reset" {
			if reason != "" {
				a.emitVMLog(name, "Win10 WHPX cold-reboot: VM exited ("+reason+"), not restarting")
			}
			return
		}
		// Watching a running VM must not block its first registration.
		retire := guestExit(a, vmKey(name))
		defer retire(false)
		a.mu.Lock()
		tr := a.vm.transitions[vmKey(name)]
		stopping := a.vm.stoppingVMs[vmKey(name)] > 0
		a.mu.Unlock()
		if watchCtx.Err() != nil || stopping || tr == "stopping" || tr == "suspending" {
			return
		}

		a.emitVMLog(name, "Win10 WHPX cold-reboot: guest requested reboot (guest-reset), restarting in a fresh Hyper-V partition...")
		a.recordTelemetryColdReboot(vmKey(name))
		restarted := false
		defer func() {
			if !restarted {
				a.clearTelemetryColdRebootPreserve(vmKey(name))
			}
		}()
		oldPID := a.cachedRunningVMPID(driver.BuiltinReimsMacOSDriverID, name)
		svc, err := a.requireLifecycleService()
		if err != nil {
			a.emitVMLog(name, "Win10 WHPX cold-reboot aborted: "+err.Error())
			return
		}
		// Wait for QEMU to finish exiting cleanly under -no-reboot. Wait on the
		// OS process handle when known so we don't race against QEMU teardown
		// even if the driver list reports stopped early.
		deadline := time.Now().Add(vmExitWaitTimeout)
		waitedPID := 0
		if oldPID > 0 {
			a.waitForVMProcessExit(watchCtx, oldPID, time.Until(deadline))
			waitedPID = oldPID
		}
		for time.Now().Before(deadline) {
			if watchCtx.Err() != nil {
				return
			}
			vms, err := svc.List(watchCtx)
			if err == nil {
				stopped := false
				for _, vm := range vms {
					if vm.DriverID != driver.BuiltinReimsMacOSDriverID || vm.Name != name {
						continue
					}
					if vm.PID != nil && *vm.PID > 0 && oldPID == 0 {
						oldPID = *vm.PID
					}
					if vm.State == "stopped" {
						stopped = true
					}
					break
				}
				if stopped {
					retire(true)
					break
				}
				if oldPID > 0 && oldPID != waitedPID {
					a.waitForVMProcessExit(watchCtx, oldPID, time.Until(deadline))
					waitedPID = oldPID
					continue
				}
			}
			select {
			case <-watchCtx.Done():
				return
			case <-time.After(300 * time.Millisecond):
			}
		}
		if oldPID > 0 && oldPID != waitedPID {
			a.waitForVMProcessExit(watchCtx, oldPID, time.Until(deadline))
		}
		if watchCtx.Err() != nil {
			return
		}
		a.waitForCommitMemoryReclaim(watchCtx, driver.BuiltinReimsMacOSDriverID, name, "Win10 WHPX cold-reboot")
		if watchCtx.Err() != nil {
			return
		}
		started, err := a.startColdRebootVM(watchCtx, myID, name, headless)
		if err != nil && watchCtx.Err() == nil {
			a.emitVMLog(name, "Win10 WHPX cold-reboot start failed: "+err.Error())
		}
		restarted = started
	}()
}

// restartMacOSVM restarts a built-in macOS VM, waiting for the old QEMU
// process and its committed memory to go away before starting again.
func (a *App) restartMacOSVM(ctx context.Context, name string) (stopped bool, err error) {
	return a.restartMacOSVMWithGrace(ctx, name, 0)
}

// restartMacOSVMWithGrace restarts a built-in macOS VM. When gracefulTimeout > 0
// and soft ACPI shutdown does not exit within gracefulTimeout (for example at
// macOS Setup Assistant or Login Window, which ignore ACPI power buttons), it
// falls back cleanly to a forced stop instead of stalling for stop_timeout_secs.
func (a *App) restartMacOSVMWithGrace(ctx context.Context, name string, gracefulTimeout time.Duration) (stopped bool, err error) {
	vm, err := a.resolveVMInfo(driver.BuiltinReimsMacOSDriverID, name)
	if err != nil {
		return false, err
	}
	err = a.withComputerUseVM(ctx, vm.Directory, func(operationCtx context.Context) error {
		stopped, err = a.restartMacOSVMLocked(operationCtx, name, gracefulTimeout)
		return err
	})
	return stopped, err
}

func (a *App) restartMacOSVMLocked(ctx context.Context, name string, gracefulTimeout time.Duration) (stopped bool, err error) {
	oldPID := a.cachedRunningVMPID(driver.BuiltinReimsMacOSDriverID, name)
	if gracefulTimeout > 0 {
		graceCtx, graceCancel := context.WithTimeout(ctx, gracefulTimeout)
		stopErr := a.stopVM(graceCtx, driver.BuiltinReimsMacOSDriverID, name, false)
		graceTimedOut := errors.Is(graceCtx.Err(), context.DeadlineExceeded) || errors.Is(stopErr, context.DeadlineExceeded)
		graceCancel()
		if stopErr != nil {
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			if !graceTimedOut {
				return false, fmt.Errorf("graceful stop before restart: %w", stopErr)
			}
			a.emitVMLog(name, fmt.Sprintf("Graceful ACPI shutdown did not exit within %s; forcing restart...", gracefulTimeout))
			if err := a.stopVM(ctx, driver.BuiltinReimsMacOSDriverID, name, true); err != nil {
				return false, err
			}
		}
	} else {
		if err := a.stopVM(ctx, driver.BuiltinReimsMacOSDriverID, name, false); err != nil {
			return false, err
		}
	}
	a.waitForVMProcessExit(ctx, oldPID, vmExitWaitTimeout)
	a.waitForCommitMemoryReclaim(ctx, driver.BuiltinReimsMacOSDriverID, name, "Restart")
	if err := ctx.Err(); err != nil {
		return true, err
	}
	svc, err := a.requireLifecycleService()
	if err != nil {
		return true, err
	}
	_, vm, err := svc.Resolve(ctx, driver.BuiltinReimsMacOSDriverID, name)
	if err != nil {
		return true, err
	}
	return true, a.startResolvedVMLocked(ctx, svc, vm)
}

// OpenVMFolder shows the VM's directory in File Explorer.
func (a *App) OpenVMFolder(name string) error {
	d, err := a.GetVMDetail(name)
	if err != nil {
		return err
	}
	if d.Directory == "" {
		return fmt.Errorf("VM %s has no directory", name)
	}
	return host.OpenFolder(d.Directory)
}
