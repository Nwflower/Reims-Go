package app

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	vmsvc "github.com/Nwflower/reims-go/internal/service/vm"
)

const (
	pollSessionDiscover = 500 * time.Millisecond
	pollBusy            = vmsvc.PollBusy
	pollSteady          = vmsvc.PollSteady
)

// vmPoller holds what the poll loop remembers between ticks. Only the loop
// touches it, so it needs no lock.
type vmPoller struct {
	a *App
	// host is inspected once: pinning only needs the static P-core mask.
	host        host.Report
	lastSig     string
	pinned      map[int]bool
	exitWatched map[int]bool
	guides      *guideTracker
	idle        vmsvc.IdleProfiles
}

func (a *App) pollVMs(ctx context.Context) {
	timer := time.NewTimer(pollBusy)
	defer timer.Stop()
	defer a.vm.dirs.Close()
	a.vm.dirs.Refresh(a.dataRootUsable, a.currentDataRoot)
	p := &vmPoller{
		a:           a,
		host:        host.Inspect(a.currentDataRoot()),
		pinned:      make(map[int]bool),
		exitWatched: make(map[int]bool),
		guides:      a.newGuideTracker(),
	}
	p.run(ctx, timer)
}

func (p *vmPoller) run(ctx context.Context, timer *time.Timer) {
	a := p.a
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-a.pollWake:
		}
		a.vm.dirs.Refresh(a.dataRootUsable, a.currentDataRoot)
		if a.dataRootUsable() {
			p.tick(ctx)
		}
		unbound, active := a.hasUnboundAgentSession(), a.hasActiveAgentSessions()
		a.mu.Lock()
		next := vmsvc.InventoryInterval(a.vm.lastVMs, a.vm.lastVMListErr, len(a.vm.transitions) > 0, a.vm.dirs.FullCoverage())
		if unbound {
			next = pollSessionDiscover
		} else if active {
			next = pollBusy
		}
		a.vm.pollInterval = next
		a.mu.Unlock()
		// Leave a full interval after slow listings. Explicit wakes still win.
		timer.Reset(next)
	}
}

// tick lists the VMs once and brings everything that follows them up to date.
func (p *vmPoller) tick(ctx context.Context) {
	a := p.a
	scan := scanInventory(a, ctx)
	vms := scan.Rows
	if scan.Err != nil {
		if a.recordVMListError(scan) {
			a.emitStateChangedScope("vm")
		}
		return
	}
	change := a.publishVMScan(scan)
	if change.live == nil {
		return
	}
	sampledAt := scan.Started
	a.syncComputerUseOwnership(vms)
	// Only VMs whose process the host neither spawned (the broker watches
	// those through their job) nor leaves to the driver (hosted) need a
	// per-PID exit watcher.
	processes := a.vmProcesses()
	procVMs := make([]driver.VMListItem, 0, len(vms))
	for _, vm := range vms {
		if !driver.IsHosted(vm.Capabilities) && !processes.Managed(vm.DriverID, vm.Name) {
			procVMs = append(procVMs, vm)
		}
	}
	vmsvc.WatchExits(ctx, procVMs, p.exitWatched, a.wakePoll)

	a.observeNativeAspectLocks(vms, sampledAt)
	for _, vm := range vms {
		if vm.RunningPID() > 0 {
			superviseInstall(a, driver.VMInfo{DriverID: vm.DriverID, Name: vm.Name, Directory: vm.Dir, State: vm.State, Headless: vm.Headless, PID: vm.PID}, vm.Headless, &p.idle)
		}
	}
	a.mu.Lock()
	loc := a.cfg.Locale
	autoPin := a.cfg.AutoPinPCores
	tm := a.shell.trayMgr
	ib := a.shell.imeBridge
	gt := a.guestTools
	a.mu.Unlock()

	for _, name := range change.stoppedBridges {
		a.stopPacketBridge(name)
		if gt != nil {
			gt.StopManagementNetwork(name)
		}
	}
	prunePinnedPIDs(p.pinned, vms)
	guidesChanged := p.guides.cancelStopped(vms)
	maps.DeleteFunc(p.idle, func(key string, _ vmsvc.FileStamp) bool { return change.live[key].RunningPID() == 0 })
	for key := range change.removed {
		a.forgetVM(key)
	}
	a.observeVMPollActivity(vms)
	if ib != nil {
		ib.SetTargets(imeTargets(vms))
	}
	if svc := a.getInputService(); svc != nil {
		var targets []host.IMETarget
		for _, vm := range vms {
			if vm.Headless {
				continue
			}
			if pid := vm.RunningPID(); pid > 0 {
				targets = append(targets, host.IMETarget{VMName: vm.Name, VMDir: vm.Dir, PID: uint32(pid)})
			}
		}
		svc.SetTargets(targets)
	}
	a.syncFullscreenHotkeyTargets()
	a.syncAspectLockTargets()
	a.reconcilePhases(scan)
	a.syncAgentSessionsOnPoll(change.live, sampledAt, scan.Observation)
	if tm != nil {
		tm.UpdateTooltip(vmsvc.TrayTooltip(loc, vms))
	}
	details := p.pinStarted(vms, loc, autoPin)
	if p.guides.startMissing(ctx, vms, details, loc) {
		guidesChanged = true
	}
	if change.signature != p.lastSig || guidesChanged || change.recovered {
		p.lastSig = change.signature
		a.emitStateChangedScope("vm")
	}
}

// recordVMListError remembers a failed listing and reports whether the error
// is new.
func (a *App) recordVMListError(scan vmsvc.Scan) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if scan.Key != inventoryKeyLocked(a) || scan.Order < max(a.vm.observed.Order, a.vm.preview.Order) {
		return false
	}
	a.vm.observed = scan.Observation
	vms, err := scan.Rows, scan.Err
	changed := a.vm.lastVMListErr == nil || a.vm.lastVMListErr.Error() != err.Error()
	a.vm.lastVMListErr = err
	if a.vm.lastVMsAt.IsZero() && a.vm.lastVMs == nil {
		a.vm.lastVMs = vms
	}
	a.vm.lastVMsAt = time.Now()
	return changed
}

// vmListChange is how a listing differs from the one before it.
type vmListChange struct {
	live           map[string]driver.VMListItem
	signature      string              // everything the UI shows about the VMs
	removed        map[string]struct{} // keys of VMs no longer listed
	stoppedBridges []string            // macOS VMs that stopped by themselves
	recovered      bool                // the previous listing failed
}

// Publish only if the library, lifecycle and mutation revision still match.
func (a *App) publishVMScan(scan vmsvc.Scan) vmListChange {
	a.mu.Lock()
	defer a.mu.Unlock()
	if scan.Key != inventoryKeyLocked(a) || scan.Order < max(a.vm.observed.Order, a.vm.preview.Order) {
		return vmListChange{}
	}
	vms := scan.Rows
	a.vm.observed = scan.Observation
	a.vm.preview = vmsvc.Scan{}
	live := make(map[string]driver.VMListItem, len(vms))
	change := vmListChange{live: live, removed: make(map[string]struct{}), recovered: a.vm.lastVMListErr != nil}
	var sig strings.Builder
	for _, vm := range vms {
		key := vmKeyForDriver(vm.DriverID, vm.Name)
		live[key] = vm
		if vmsvc.TransitionDone(a.vm.transitions[key], vm.State) {
			delete(a.vm.transitions, key)
			if vm.State == "stopped" {
				delete(a.vm.pendingChanges, key)
			}
		}
		vmsvc.AppendPollSignature(&sig, key, a.vm.transitions[key], vm)
	}
	change.signature = sig.String()
	a.vm.live = live
	a.vm.details.Reconcile(live)
	if root := a.hostAPI.traceRoot; root != nil {
		root.Metadata.Reconcile(live)
	}

	// gone reports whether key is no longer listed, and notes it as removed.
	gone := func(key string) bool {
		if _, ok := live[key]; ok {
			return false
		}
		change.removed[key] = struct{}{}
		return true
	}
	for key := range a.vm.installSupervisors {
		gone(key)
	}
	for key := range a.vm.installSupervisorNotBefore {
		gone(key)
	}
	for key := range a.vm.rebootWatchers {
		gone(key)
	}
	maps.DeleteFunc(a.vm.procSamples, func(key string, _ host.ProcessSample) bool { return gone(key) })
	for _, prev := range a.vm.lastVMs {
		key := vmKeyForDriver(prev.DriverID, prev.Name)
		if gone(key) || prev.State != "running" || prev.DriverID != driver.BuiltinReimsMacOSDriverID {
			continue
		}
		if tr := a.vm.transitions[key]; tr != "starting" && tr != "resuming" && live[key].State != "running" {
			change.stoppedBridges = append(change.stoppedBridges, prev.Name)
		}
	}
	a.vm.lastVMs = append([]driver.VMListItem{}, vms...)
	a.vm.lastVMsAt = time.Now()
	a.vm.lastVMListErr = nil
	return change
}

// forgetVM releases everything held for a VM that is no longer listed.
func (a *App) forgetVM(key string) {
	name := vmNameFromKey(key)
	ref, parsed := driver.ParseVMRef(key)
	if parsed && ref.DriverID == driver.BuiltinReimsMacOSDriverID {
		a.stopPacketBridge(name)
	}
	a.forgetComputerUseOwnedVM(key)
	a.clearVMActivity(key)
	// A disabled driver's VMs may leave the list without being deleted.
	if parsed && a.driverFor(driver.VMInfo{DriverID: ref.DriverID}) != nil {
		a.discardMaterializedSecretsForVM(key)
	}
	a.mu.Lock()
	delete(a.vm.transitions, key)
	delete(a.vm.pendingChanges, key)
	delete(a.display.aspectLockResolutions, key)
	delete(a.vm.guideRecheckVMs, name)
	delete(a.vm.pendingGuideHandoffs, name)
	gt := a.guestTools
	a.mu.Unlock()
	if !parsed || ref.DriverID == driver.BuiltinReimsMacOSDriverID {
		// These helpers are keyed by bare name and belong to macOS VMs only.
		a.stopVMMonitor(name)
		a.releaseVMTyping(name)
		a.releaseVMThumbnail(name)
	} else {
		a.releaseVMTypingForDriver(ref.DriverID, ref.Name)
		a.releaseVMThumbnailForDriver(ref.DriverID, ref.Name)
	}
	if parsed {
		a.stateTable().Delete(ref)
	}
	a.cancelRebootWatcherKey(key)
	a.cancelInstallSupervisor(key)
	if gt != nil {
		gt.UnregisterVM(key)
	}
}

// imeTargets lists the running VMs the remote IME bridge can type into. It
// types through the macOS guest's tools.
func imeTargets(vms []driver.VMListItem) []host.IMETarget {
	var targets []host.IMETarget
	for _, vm := range vms {
		if vm.Headless {
			continue
		}
		if pid := vm.RunningPID(); pid > 0 && driver.SupportsCapability(vm.Capabilities, driver.CapGuestTools) {
			targets = append(targets, host.IMETarget{VMName: vm.Name, VMDir: vm.Dir, PID: uint32(pid)})
		}
	}
	return targets
}

// pinStarted applies the CPU affinity of VMs that started since the last tick.
// It returns the details it looked up, by VM key.
func (p *vmPoller) pinStarted(vms []driver.VMListItem, loc i18n.Locale, autoPin bool) map[string]driver.VMInfo {
	details := make(map[string]driver.VMInfo)
	for _, vm := range vms {
		pid := vm.RunningPID()
		if pid == 0 || p.pinned[pid] || driver.IsHosted(vm.Capabilities) || !driver.SupportsCapability(vm.Capabilities, driver.CapAffinity) {
			continue
		}
		det, err := p.a.resolveVMInfo(vm.DriverID, vm.Name)
		if err != nil {
			// Try again next tick: the runtime may still be starting.
			continue
		}
		p.pinned[pid] = true
		vmDir := vm.Dir
		if vmDir == "" {
			vmDir = det.Directory
		}
		if det.Directory == "" {
			det.Directory = vmDir
		}
		details[vmKeyForDriver(vm.DriverID, vm.Name)] = det
		ref := driver.NewVMRef(vm.DriverID, vm.Name)
		if line, _ := p.a.vmProcesses().ApplyAffinity(loc, p.host, ref, vmDir, autoPin, pid, det.CPUs, false); line != "" {
			p.a.emitVMLogForDriver(vm.DriverID, vm.Name, line)
		}
	}
	return details
}

func inventoryKeyLocked(a *App) vmsvc.InventoryKey {
	k := vmsvc.InventoryKey{Generation: a.shell.dataRootGen, Revision: a.vm.revision, Service: a.lifecycleSvc}
	if a.cfg != nil {
		k.Root = a.cfg.DataRoot
	}
	return k
}

func observeInventory(a *App) (vmsvc.Observation, error) {
	a.confirm.mu.Lock()
	defer a.confirm.mu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	_, err := lifecycleLocked(a)
	return vmsvc.Observation{Key: inventoryKeyLocked(a), Order: a.vm.scanner.Next(), Grants: a.confirm.grantSeq, Prompts: a.confirm.inFlightSeq}, err
}

func scanInventory(a *App, ctx context.Context) vmsvc.Scan {
	sample, err := observeInventory(a)
	if err != nil {
		return vmsvc.Scan{Observation: sample, Err: err}
	}
	return a.vm.scanner.List(ctx, sample)
}

func recheckVMs(a *App, ctx context.Context) ([]driver.VMListItem, error) {
	sample, err := observeInventory(a)
	if err != nil {
		return nil, err
	}
	rows, err := vmsvc.Recheck(ctx, sample.Key)
	a.mu.Lock()
	defer a.mu.Unlock()
	if sample.Key != inventoryKeyLocked(a) {
		return nil, context.Canceled
	}
	if _, unavailable := lifecycleLocked(a); unavailable != nil {
		return nil, unavailable
	}
	return rows, err
}

func (a *App) listVMsInternal(ctx context.Context) ([]driver.VMListItem, error) {
	scan := scanInventory(a, ctx)
	return slices.Clone(scan.Rows), scan.Err
}

// stateTable returns the table of driver-reported VM states (nil-safe to use).
func (a *App) stateTable() *driver.StateTable {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.vmStateTable
}

func (a *App) vmProcesses() vmsvc.Processes {
	a.mu.Lock()
	mgr := a.pluginMgr
	a.mu.Unlock()
	if mgr == nil {
		return vmsvc.Processes{}
	}
	return vmsvc.Processes{Broker: mgr.Broker()}
}

// runningPIDs is the set of process IDs of the running VMs.
func runningPIDs(vms []driver.VMListItem) map[int]bool {
	running := make(map[int]bool, len(vms))
	for _, vm := range vms {
		if pid := vm.RunningPID(); pid > 0 {
			running[pid] = true
		}
	}
	return running
}

// Native window checks see both raw reims-ctl rows (no ID) and routed lists.
func runningPIDByName(vms []driver.VMListItem, name string) int {
	ref := driver.NewVMRef(driver.BuiltinReimsMacOSDriverID, name)
	for _, vm := range vms {
		if driver.NewVMRef(vm.DriverID, vm.Name) == ref {
			if pid := liveFyRunPID(vm.Dir); pid > 0 {
				return pid
			}
			return vm.RunningPID()
		}
	}
	return 0
}

func prunePinnedPIDs(pinned map[int]bool, vms []driver.VMListItem) {
	running := runningPIDs(vms)
	maps.DeleteFunc(pinned, func(pid int, _ bool) bool { return !running[pid] })
}

// Allow the next poll three seconds of slack. wakePoll invalidates immediately.
func (v *vmInventoryController) pollFresh() bool {
	return !v.lastVMsAt.IsZero() && time.Since(v.lastVMsAt) <= cmp.Or(v.pollInterval, pollSteady)+3*time.Second
}

// Keep on-demand scans separate so the next poll can still reconcile removals.
func (a *App) polledVMs(ctx context.Context) ([]driver.VMListItem, error) {
	rows, err := readInventory(a, ctx)
	return slices.Clone(rows), err
}

func readInventory(a *App, ctx context.Context) ([]driver.VMListItem, error) {
	scan := readSnapshot(a, ctx)
	return scan.Rows, scan.Err
}

func readSnapshot(a *App, ctx context.Context) vmsvc.Scan {
	a.mu.Lock()
	cached := func() vmsvc.Scan {
		return vmsvc.Scan{Observation: a.vm.observed, Rows: a.vm.lastVMs, Live: a.vm.live, Err: a.vm.lastVMListErr}
	}
	if a.vm.pollFresh() {
		defer a.mu.Unlock()
		return cached()
	}
	if p := a.vm.preview; p.Key == inventoryKeyLocked(a) && p.Order != 0 && time.Since(p.Started) < pollBusy {
		a.mu.Unlock()
		return p
	}
	a.mu.Unlock()
	scan := scanInventory(a, ctx)
	a.mu.Lock()
	defer a.mu.Unlock()
	if scan.Key != inventoryKeyLocked(a) {
		return vmsvc.Scan{Err: context.Canceled}
	}
	if a.vm.pollFresh() {
		return cached()
	}
	if scan.Err == nil {
		if a.vm.preview.Key == scan.Key && a.vm.preview.Order > scan.Order {
			return a.vm.preview
		}
		a.vm.preview = scan
	}
	return scan
}

func (a *App) polledVMForDriver(driverID, name string) (driver.VMListItem, bool) {
	return readSnapshot(a, context.Background()).Lookup(driverID, name)
}

// wakePoll marks the polled list stale and runs pollVMs now. Call it after
// anything that changes which VMs exist or run.
func (a *App) wakePoll() {
	a.mu.Lock()
	var root string
	if a.cfg != nil {
		root = a.cfg.DataRoot
	}
	a.vm.lastVMsAt = time.Time{}
	a.vm.revision++
	a.vm.details = nil
	a.vm.preview = vmsvc.Scan{}
	a.mu.Unlock()
	if root != "" {
		host.InvalidateVMDiskChains(root)
	}
	signalPoll(a)
}

func signalPoll(a *App) {
	select {
	case a.pollWake <- struct{}{}:
	default:
	}
}
