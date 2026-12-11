package app

import (
	"log"
	"os"
	"runtime"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

type nativeAspectLock struct {
	pid       int
	createdAt int64
	startedAt time.Time
}

type cachedAspectLockResolution struct {
	pid        int
	ratioW     int
	ratioH     int
	ok         bool
	errMessage string
}

func (a *App) beginAspectLockLaunch(key string) {
	a.mu.Lock()
	if a.display.aspectLockStarting == nil {
		a.display.aspectLockStarting = make(map[string]*bool)
	}
	a.display.aspectLockStarting[key] = nil
	a.mu.Unlock()
	a.syncAspectLockTargets()
}

func (a *App) finishAspectLockLaunch(key string, result driver.StartResult, err error) {
	a.mu.Lock()
	changedDuringLaunch := a.display.aspectLockStarting[key]
	delete(a.display.aspectLockStarting, key)
	if err == nil {
		delete(a.display.nativeAspectLocks, key)
		delete(a.display.aspectLockResolutions, key)
		if result.NativeWindowAspectLock {
			if a.display.nativeAspectLocks == nil {
				a.display.nativeAspectLocks = make(map[string]nativeAspectLock)
			}
			a.display.nativeAspectLocks[key] = nativeAspectLock{startedAt: time.Now()}
		}
		a.setPendingAspectLockLocked(key, !result.NativeWindowAspectLock || changedDuringLaunch == nil || *changedDuringLaunch)
	}
	a.mu.Unlock()
	a.syncAspectLockTargets()
}

// A list request already in flight when Start returned can still report the
// old process or the stopped VM. Wait for a fresh list to bind the new PID.
func (a *App) observeNativeAspectLocks(vms []driver.VMListItem, sampledAt time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	seen := make(map[string]struct{})
	for _, vm := range vms {
		if vm.DriverID != driver.BuiltinReimsMacOSDriverID || driver.IsHosted(vm.Capabilities) {
			continue
		}
		key := vmKeyForDriver(vm.DriverID, vm.Name)
		seen[key] = struct{}{}
		pid := 0
		if vm.PID != nil {
			pid = *vm.PID
		}
		a.nativeAspectLockedLocked(key, vm.Dir, vm.State, pid, sampledAt)
	}
	for key, native := range a.display.nativeAspectLocks {
		if _, listed := seen[key]; listed {
			continue
		}
		if _, starting := a.display.aspectLockStarting[key]; !starting && !sampledAt.Before(native.startedAt) {
			a.clearNativeAspectLockLocked(key, "")
		}
	}
}

// nativeAspectLockedLocked reconciles a fresh VM observation with the identity
// saved at launch. Some detail and early list responses omit the PID.
func (a *App) nativeAspectLockedLocked(key, dir, state string, pid int, sampledAt time.Time) bool {
	native, tracked := a.display.nativeAspectLocks[key]
	if _, starting := a.display.aspectLockStarting[key]; starting || sampledAt.Before(native.startedAt) || dir == "" {
		return false
	}
	if state != "running" && state != "paused" {
		a.clearNativeAspectLockLocked(key, dir)
		return false
	}
	record, err := vmstart.ReadNativeAspectLockRuntime(dir)
	missingRecord := os.IsNotExist(err)
	if missingRecord {
		if !tracked {
			return false
		}
		record = vmstart.NativeAspectLockRuntime{PID: native.pid, CreatedAt: native.createdAt}
	} else if err != nil {
		log.Printf("[app] read native aspect lock record for %s: %v", key, err)
		a.clearNativeAspectLockLocked(key, dir)
		return false
	}
	if pid == 0 {
		filePID, pidErr := vmstart.ReadQEMUPID(dir)
		switch {
		case pidErr == nil:
			pid = filePID
		case os.IsNotExist(pidErr):
			// A fresh list can identify this launch before qemu.pid appears,
			// and a reopened client can verify the PID saved in the runtime record.
			if native.pid > 0 {
				pid = native.pid
			} else if !missingRecord && record.PID > 0 {
				pid = record.PID
			} else {
				return tracked && missingRecord
			}
		default:
			log.Printf("[app] read QEMU PID for %s: %v", key, pidErr)
			a.clearNativeAspectLockLocked(key, dir)
			return false
		}
	}
	binding := missingRecord && native.pid == 0
	if pid <= 0 || uint64(pid) > 1<<32-1 || (!binding && record.PID != pid) {
		a.clearNativeAspectLockLocked(key, dir)
		return false
	}
	lookup := host.ProcessCreateTime
	if a.display.aspectLockProcessCreateTime != nil {
		lookup = a.display.aspectLockProcessCreateTime
	}
	createdAt, ok := lookup(uint32(pid))
	if (runtime.GOOS == "windows" || a.display.aspectLockProcessCreateTime != nil) && (!ok || createdAt == 0 || (!binding && record.CreatedAt != createdAt)) {
		a.clearNativeAspectLockLocked(key, dir)
		return false
	}
	if binding {
		record = vmstart.NativeAspectLockRuntime{PID: pid, CreatedAt: createdAt}
		if err := vmstart.SaveNativeAspectLockRuntime(dir, record); err != nil {
			log.Printf("[app] save native aspect lock record for %s: %v", key, err)
		}
	}
	if a.display.nativeAspectLocks == nil {
		a.display.nativeAspectLocks = make(map[string]nativeAspectLock)
	}
	a.display.nativeAspectLocks[key] = nativeAspectLock{pid: record.PID, createdAt: record.CreatedAt, startedAt: native.startedAt}
	return true
}

func (a *App) clearNativeAspectLockLocked(key, dir string) {
	if dir != "" {
		if err := vmstart.ClearNativeAspectLockRuntime(dir); err != nil {
			log.Printf("[app] clear native aspect lock record for %s: %v", key, err)
		}
	}
	if _, tracked := a.display.nativeAspectLocks[key]; tracked {
		delete(a.display.nativeAspectLocks, key)
		a.setPendingAspectLockLocked(key, true)
	}
}

func (a *App) setPendingAspectLockLocked(key string, enabled bool) {
	if enabled && len(a.vm.pendingChanges[key]) == 0 {
		return
	}
	pending := mergePendingChanges(a.vm.pendingChanges[key], []PendingChange{newPendingAspectLock(enabled)})
	if len(pending) == 0 {
		delete(a.vm.pendingChanges, key)
	} else {
		a.vm.pendingChanges[key] = pending
	}
}

func (a *App) syncAspectLockTargets() map[string]bool {
	if runtime.GOOS != "windows" {
		return nil
	}
	a.display.aspectLockSyncMu.Lock()
	defer a.display.aspectLockSyncMu.Unlock()
	a.mu.Lock()
	vms, root := a.vm.lastVMs, a.cfg.DataRoot
	a.mu.Unlock()
	targets := make(map[string]host.AspectLockTarget)
	livePIDs := make(map[string]int, len(vms))
	for _, vm := range vms {
		key := vmKeyForDriver(vm.DriverID, vm.Name)
		if pid := vm.RunningPID(); pid > 0 {
			livePIDs[key] = pid
		}
		if target, ok := a.aspectLockTarget(vm); ok {
			targets[key] = target
		}
	}
	a.mu.Lock()
	if root != a.cfg.DataRoot {
		a.mu.Unlock()
		return nil
	}
	for key, cached := range a.display.aspectLockResolutions {
		if livePIDs[key] != cached.pid {
			delete(a.display.aspectLockResolutions, key)
		}
	}
	var active []host.AspectLockTarget
	activeKeys := make(map[string]bool, len(targets))
	for _, vm := range a.vm.lastVMs {
		key := vmKeyForDriver(vm.DriverID, vm.Name)
		if target, ok := targets[key]; ok && vm.RunningPID() == int(target.PID) && !a.aspectLockSuppressedLocked(key, int(target.PID)) {
			active = append(active, target)
			activeKeys[key] = true
			a.clearPendingAspectLockEnableLocked(key)
		}
	}
	a.mu.Unlock()
	a.display.aspectLock.Sync(active)
	return activeKeys
}

func (a *App) clearPendingAspectLockEnableLocked(key string) {
	existing := a.vm.pendingChanges[key]
	if len(existing) == 0 {
		return
	}
	for _, change := range existing {
		if change.Field == "lock_aspect_ratio" && change.From == "false" && change.To == "true" {
			pending := mergePendingChanges(existing, []PendingChange{{Field: "lock_aspect_ratio", From: "false", To: "false"}})
			if len(pending) == 0 {
				delete(a.vm.pendingChanges, key)
			} else {
				a.vm.pendingChanges[key] = pending
			}
			return
		}
	}
}

func (a *App) aspectLockTarget(vm driver.VMListItem) (host.AspectLockTarget, bool) {
	pid := vm.RunningPID()
	if vm.DriverID != driver.BuiltinReimsMacOSDriverID || pid == 0 || driver.IsHosted(vm.Capabilities) {
		return host.AspectLockTarget{}, false
	}
	key := vmKeyForDriver(vm.DriverID, vm.Name)
	a.mu.Lock()
	suppressed := a.aspectLockSuppressedLocked(key, pid)
	cached, hasCached := a.display.aspectLockResolutions[key]
	a.mu.Unlock()
	if suppressed || !vmstart.ReadVMDisplay(vm.Dir).LockAspectRatio {
		return host.AspectLockTarget{}, false
	}
	if hasCached && cached.pid == pid && cached.errMessage == "" {
		if !cached.ok {
			return host.AspectLockTarget{}, false
		}
		return host.AspectLockTarget{PID: uint32(pid), RatioW: cached.ratioW, RatioH: cached.ratioH}, true
	}
	resolution, err := a.macOSAspectLockResolution(vm.Name)
	if err != nil {
		msg := err.Error()
		a.mu.Lock()
		prev := a.display.aspectLockResolutions[key]
		if a.display.aspectLockResolutions == nil {
			a.display.aspectLockResolutions = make(map[string]cachedAspectLockResolution)
		}
		a.display.aspectLockResolutions[key] = cachedAspectLockResolution{pid: pid, errMessage: msg}
		a.mu.Unlock()
		if prev.pid != pid || prev.errMessage != msg {
			log.Printf("[app] read %s display settings for aspect lock: %v", vm.Name, err)
		}
		return host.AspectLockTarget{}, false
	}
	w, h, ok := host.ParseResolution(resolution)
	a.mu.Lock()
	if a.display.aspectLockResolutions == nil {
		a.display.aspectLockResolutions = make(map[string]cachedAspectLockResolution)
	}
	a.display.aspectLockResolutions[key] = cachedAspectLockResolution{pid: pid, ratioW: w, ratioH: h, ok: ok}
	a.mu.Unlock()
	return host.AspectLockTarget{PID: uint32(pid), RatioW: w, RatioH: h}, ok
}

func (a *App) aspectLockSuppressedLocked(key string, pid int) bool {
	if _, starting := a.display.aspectLockStarting[key]; starting || a.vm.transitions[key] == "stopping" || a.vm.transitions[key] == "suspending" {
		return true
	}
	for vmKey, native := range a.display.nativeAspectLocks {
		if vmKey == key || native.pid == pid {
			return true
		}
	}
	return false
}
