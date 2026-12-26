package app

import (
	"context"
	"strings"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/macos/guest"
	"github.com/Nwflower/reims-go/internal/macos/installguide"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/macos/startprep"
	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// getInstallGuideManager returns the active VM-window install guide manager
// provided by builtin.guest.macos, or nil when disabled.
func (a *App) getInstallGuideManager() *installguide.Manager {
	a.mu.Lock()
	mgr := a.pluginMgr
	a.mu.Unlock()
	if mgr == nil {
		return nil
	}
	raw, ok := mgr.Registry().LookupService(guest.ServiceInstallGuide)
	if !ok {
		return nil
	}
	gm, _ := raw.(*installguide.Manager)
	return gm
}

// installGuideEnabled reports whether the VM-window installation guide service is active.
func (a *App) installGuideEnabled() bool {
	return a.getInstallGuideManager() != nil
}

func (a *App) guidePreferences() (i18n.Locale, installguide.Theme) {
	a.mu.Lock()
	rawLoc := a.cfg.Locale
	th := a.shell.themeMode
	a.mu.Unlock()
	return i18n.EffectiveLocale(rawLoc), installguide.Theme(th)
}

func (a *App) bindGuideEvents(ctx context.Context) {
	wailsRuntime.EventsOn(ctx, "reims:theme", func(data ...any) {
		if len(data) != 1 {
			return
		}
		raw, _ := data[0].(string)
		theme := installguide.Theme(raw)
		if theme == installguide.ThemeLight || theme == installguide.ThemeDark {
			a.mu.Lock()
			a.shell.themeMode = string(theme)
			a.mu.Unlock()
		}
	})
}

func (a *App) unfoldInstallGuide(name string, pid int) {
	if gm := a.getInstallGuideManager(); gm != nil {
		gm.Unfold(name, pid)
	}
}

// A queued recovery picker ("want") applies at the next boot. The guide
// describes the running boot, including one already running when the app opens.
func installGuideKind(d reims.VMDetail) (installguide.Kind, bool) {
	if d.HasInstaller {
		if reims.IsOfflineInstallerPath(d.InstallerPath) {
			return installguide.Offline, true
		}
		return installguide.Online, true
	}
	return installguide.BuiltIn, startprep.ReadRecoveryMarker(d.Directory) == "on"
}

func (a *App) suppressInstallGuideForVM(name string) bool {
	if gm := a.getInstallGuideManager(); gm != nil && name != "" {
		return gm.Cancel(name)
	}
	return false
}

func (a *App) markInstallGuideRecheck(name string) {
	name = strings.TrimSpace(name)
	if name == "" {
		return
	}
	a.mu.Lock()
	if a.vm.guideRecheckVMs == nil {
		a.vm.guideRecheckVMs = map[string]bool{}
	}
	a.vm.guideRecheckVMs[name] = true
	a.mu.Unlock()
}

func (a *App) consumeInstallGuideRecheck(name string) bool {
	if name == "" {
		return false
	}
	a.mu.Lock()
	ok := a.vm.guideRecheckVMs[name]
	if ok {
		delete(a.vm.guideRecheckVMs, name)
	}
	a.mu.Unlock()
	return ok
}

func (a *App) setPendingInstallGuideHandoff(name, step string) {
	name = strings.TrimSpace(name)
	if name == "" || step == "" {
		return
	}
	a.mu.Lock()
	if a.vm.pendingGuideHandoffs == nil {
		a.vm.pendingGuideHandoffs = map[string]string{}
	}
	// Preserve a pending desktop handoff if already scheduled.
	if cur := a.vm.pendingGuideHandoffs[name]; cur != string(installguide.StepDesktop) || step == string(installguide.StepDesktop) {
		a.vm.pendingGuideHandoffs[name] = step
	}
	a.mu.Unlock()
}

func (a *App) hasPendingInstallGuideHandoff(name string) bool {
	if name == "" {
		return false
	}
	a.mu.Lock()
	_, ok := a.vm.pendingGuideHandoffs[name]
	a.mu.Unlock()
	return ok
}

func (a *App) applyPendingInstallGuideHandoff(name, dir string) {
	if name == "" || dir == "" {
		return
	}
	a.mu.Lock()
	step, ok := a.vm.pendingGuideHandoffs[name]
	if ok {
		delete(a.vm.pendingGuideHandoffs, name)
	}
	a.mu.Unlock()
	if ok && step != "" {
		_ = installguide.AdvancePostInstallHandoff(dir, name, installguide.Offline, installguide.PostInstallStep(step))
	}
}

func isMacOSDriverID(driverID string) bool {
	id := driver.CanonicalDriverID(strings.TrimSpace(driverID))
	return id == "" || id == driver.BuiltinReimsMacOSDriverID
}

func (a *App) cachedVMDir(driverID, name string) string {
	driverID = driver.CanonicalDriverID(driverID)
	if driverID == "" {
		driverID = driver.BuiltinReimsMacOSDriverID
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, vm := range a.vm.lastVMs {
		if vm.Name == name && driver.CanonicalDriverID(vm.DriverID) == driverID && strings.TrimSpace(vm.Dir) != "" {
			return strings.TrimSpace(vm.Dir)
		}
	}
	return ""
}

func (a *App) cachedRunningVMPID(driverID, name string) int {
	driverID = driver.CanonicalDriverID(driverID)
	if driverID == "" {
		driverID = driver.BuiltinReimsMacOSDriverID
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, vm := range a.vm.lastVMs {
		if vm.Name == name && driver.CanonicalDriverID(vm.DriverID) == driverID && vm.State == "running" && vm.PID != nil && *vm.PID > 0 {
			return *vm.PID
		}
	}
	return 0
}

// restoreManualInstallGuideFallback ensures the original manual installation
// guide is re-evaluated (or unfolded if already active in compact form) when a
// plugin cannot run — for example after the user denies protected-phase or
// plugin execution permission.
func (a *App) restoreManualInstallGuideFallback(driverID, vmName string) bool {
	vmName = strings.TrimSpace(vmName)
	if vmName == "" || !isMacOSDriverID(driverID) {
		return false
	}
	vmKey := vmKeyForDriver(driverID, vmName)
	a.dismissCompletedOverlay(vmKey)
	a.markInstallGuideRecheck(vmName)
	if gm := a.getInstallGuideManager(); gm != nil {
		if pid := a.cachedRunningVMPID(driverID, vmName); pid > 0 && gm.HasActive(vmName, pid) {
			gm.Unfold(vmName, pid)
		}
	}
	a.wakePoll()
	a.emitStateChanged()
	return a.installGuideEnabled()
}

// prepareInstallGuideFinishHandoff snapshots a macOS VM's recovery state BEFORE
// `finish_install` modifies disk/recovery markers, returning a commit callback
// that persists the matching post-install manual guide checkpoint once
// `finish_install` succeeds.
func (a *App) prepareInstallGuideFinishHandoff(vm driver.VMInfo) func(running bool, pid int) bool {
	if driver.CanonicalDriverID(vm.DriverID) != driver.BuiltinReimsMacOSDriverID {
		return func(bool, int) bool { return false }
	}
	if vm.Directory == "" {
		vm.Directory = a.cachedVMDir(vm.DriverID, vm.Name)
	}
	d, err := macOSDetailFromVMInfo(vm)
	if err != nil || d.Directory == "" {
		return func(bool, int) bool { return false }
	}
	kind, recovery := installGuideKind(d)
	if !recovery {
		return func(bool, int) bool { return false }
	}
	step := installguide.StepSetup
	if kind == installguide.BuiltIn {
		step = installguide.StepRestored
	}
	vmName, vmDir, media := vm.Name, d.Directory, d.InstallerPath
	return func(running bool, pid int) bool {
		var restartFrom uint32
		if running && pid > 0 {
			restartFrom = uint32(pid)
		}
		return installguide.SavePostInstallHandoff(vmDir, vmName, kind, media, step, restartFrom) == nil
	}
}

// prepareInstallGuideRestoreAfterSession ensures the original manual install
// guide will reappear on the VM window after an auto-install or Agent session
// exits (whether stopped manually by the user, failed, plugin-disabled, or
// completed). It returns true when the native VM-window install guide is
// enabled and will take over the VM window so any colliding completed session
// island is dismissed cleanly.
func (a *App) prepareInstallGuideRestoreAfterSession(sess *agentSession, completed bool) bool {
	if sess == nil || sess.vmName == "" {
		return false
	}
	if !isMacOSDriverID(sess.driverID) {
		return false
	}
	vmDir := strings.TrimSpace(sess.vmDir)
	if vmDir == "" {
		vmDir = a.cachedVMDir(sess.driverID, sess.vmName)
	}

	var targetStep installguide.PostInstallStep
	if sess.isAutoInstall {
		switch {
		case completed && (strings.EqualFold(sess.autoInstallMode, "full") || (sess.autoInstallMode == "" && sess.sawSetupAssistant)):
			targetStep = installguide.StepDesktop
		case completed:
			targetStep = installguide.StepSetup
		case sess.stage == "stage6_desktop_ready":
			targetStep = installguide.StepDesktop
		case sess.finishInstallDone || sess.stage == "stage5_setup_assistant" || sess.stage == "stage5_wait_reboot":
			targetStep = installguide.StepSetup
		}
	}
	if targetStep != "" {
		if vmDir != "" {
			_ = installguide.AdvancePostInstallHandoff(vmDir, sess.vmName, installguide.Offline, targetStep)
		} else {
			a.setPendingInstallGuideHandoff(sess.vmName, string(targetStep))
		}
	}

	a.markInstallGuideRecheck(sess.vmName)

	if !a.installGuideEnabled() {
		return false
	}
	if sess.isAutoInstall || sess.finishInstallDone || sess.suppressedInstallGuide {
		return true
	}
	if vmDir != "" && installguide.HasPostInstallCheckpoint(vmDir, sess.vmName) {
		return true
	}
	return a.hasPendingInstallGuideHandoff(sess.vmName)
}

// guideTracker follows the install guides of running VMs for the poll loop.
type guideTracker struct {
	a       *App
	mgr     *installguide.Manager // nil while the guide service is disabled
	checked map[int]bool          // PIDs already offered a guide by mgr
}

func (a *App) newGuideTracker() *guideTracker {
	return &guideTracker{a: a, mgr: a.getInstallGuideManager(), checked: make(map[int]bool)}
}

// cancelStopped closes the guides of VMs that stopped and reports whether any
// did. A restarted guide service checks every running VM again.
func (t *guideTracker) cancelStopped(vms []driver.VMListItem) bool {
	prunePinnedPIDs(t.checked, vms)
	if mgr := t.a.getInstallGuideManager(); mgr != t.mgr {
		clear(t.checked)
		t.mgr = mgr
	}
	return t.mgr != nil && t.mgr.CancelStopped(runningPIDs(vms))
}

// startMissing opens the guide of running VMs that need one and reports
// whether any opened. details holds VM details already looked up, by VM key.
func (t *guideTracker) startMissing(ctx context.Context, vms []driver.VMListItem, details map[string]driver.VMInfo, loc i18n.Locale) bool {
	if t.mgr == nil {
		return false
	}
	started := false
	for _, vm := range vms {
		// The install guide belongs to the macOS installer flow.
		if !driver.SupportsCapability(vm.Capabilities, driver.CapOpenCore) {
			continue
		}
		pid := vm.RunningPID()
		if pid == 0 || vm.Headless {
			// Old PIDs were already pruned by prunePinnedPIDs; clear any stale recheck flag.
			if pid == 0 {
				t.a.consumeInstallGuideRecheck(vm.Name)
			}
			continue
		}
		vmKey := vmKeyForDriver(vm.DriverID, vm.Name)
		if t.a.hasActiveAgentSession(vmKey) {
			// While an Agent/auto-install session owns the VM, never cache pid as
			// checked so the original manual guide is re-evaluated as soon as it ends.
			delete(t.checked, pid)
			continue
		}
		if t.a.consumeInstallGuideRecheck(vm.Name) {
			delete(t.checked, pid)
			if t.mgr.HasActive(vm.Name, pid) {
				t.mgr.Unfold(vm.Name, pid)
			}
		}
		if t.checked[pid] {
			continue
		}
		det, ok := details[vmKey]
		if !ok {
			var err error
			if det, err = t.a.resolveVMInfo(vm.DriverID, vm.Name); err != nil {
				continue
			}
			if det.Directory == "" {
				det.Directory = vm.Dir
			}
		}
		t.a.applyPendingInstallGuideHandoff(vm.Name, det.Directory)
		if t.a.hasActiveAgentSession(vmKey) {
			delete(t.checked, pid)
			continue
		}
		t.checked[pid] = true
		if t.a.maybeStartInstallGuide(ctx, t.mgr, vm.Name, pid, det, loc) {
			started = true
		} else if t.a.hasActiveAgentSession(vmKey) {
			delete(t.checked, pid)
		}
	}
	return started
}

func (a *App) maybeStartInstallGuide(ctx context.Context, gm *installguide.Manager, name string, pid int, vm driver.VMInfo, loc i18n.Locale) bool {
	if gm == nil || pid <= 0 || gm.HasActive(name, pid) {
		return false
	}
	vmKey := vm.Ref().Key()
	if a.hasActiveAgentSession(vmKey) {
		return false
	}
	d, err := macOSDetailFromVMInfo(vm)
	if err != nil {
		return false
	}
	kind, recovery := installGuideKind(d)
	g := installguide.Guide{
		Name:          name,
		PID:           uint32(pid),
		Locale:        loc,
		GuestLang:     d.GuestLang,
		Kind:          kind,
		ToolsAttached: reims.HasGuestToolsArgs(d.ExtraArgs),
	}
	if !g.Resume(d.Directory, d.InstallerPath, recovery) {
		return false
	}
	if !gm.Start(ctx, a.buildInstallGuide(ctx, g, d)) {
		return false
	}
	if a.hasActiveAgentSession(vmKey) {
		gm.Cancel(name)
		return false
	}
	a.dismissCompletedOverlay(vmKey)
	return true
}

func (a *App) buildInstallGuide(ctx context.Context, g installguide.Guide, d reims.VMDetail) installguide.Guide {
	name, pid := g.Name, int(g.PID)
	g.CurrentPreferences = a.guidePreferences
	if d.Graphics == "vmware-svga" {
		g.ReleaseKeys = "Ctrl+Alt+G"
	} else if d.Capture {
		g.ReleaseKeys = "Ctrl+Alt+Win"
	}
	// The panel may have been open across a shutdown. Re-list instead of
	// using the poll cache before acting on a VM addressed by name.
	checkBoot := func() error {
		vms, err := a.listVMsInternal(ctx)
		if err != nil {
			return err
		}
		for _, vm := range vms {
			if vm.Name == name && vm.RunningPID() == pid {
				return ctx.Err()
			}
		}
		loc, _ := a.guidePreferences()
		return i18n.NewCodedError(loc, "E_GUIDE_INSTANCE_CHANGED", "guide.err.instance_changed", i18n.Vars{"name": name}, nil)
	}
	g.TypeText = func(text string) error {
		if err := checkBoot(); err != nil {
			return err
		}
		_, err := a.TypeText("", name, text)
		return err
	}
	g.FinishRecovery = func() error {
		if err := checkBoot(); err != nil {
			return err
		}
		return a.FinishInstall(name)
	}
	g.AttachImage = func(path string) error {
		if err := checkBoot(); err != nil {
			return err
		}
		_, err := a.AttachInstaller(name, path)
		return err
	}
	g.LogError = func(err error) { a.emitVMLog(name, "Installation guide: "+err.Error()) }
	g.AttachTools = func() error {
		if err := checkBoot(); err != nil {
			return err
		}
		return a.AttachGuestTools(name)
	}
	g.Restart = func() error {
		if err := checkBoot(); err != nil {
			return err
		}
		release, err := a.beginVMStart()
		if err != nil {
			return err
		}
		defer release()
		stopped, err := a.restartMacOSVM(a.baseCtx(), name)
		if stopped && err != nil {
			// The guest window has closed, so report start failures via the tray.
			loc, _ := a.guidePreferences()
			title := i18n.M(loc, "guide.err.restart_failed", i18n.Vars{"name": name})
			a.emitVMLog(name, title+": "+err.Error())
			a.mu.Lock()
			tm := a.shell.trayMgr
			a.mu.Unlock()
			if tm != nil {
				tm.Notify(title, err.Error(), true)
			}
		}
		return err
	}
	return g
}
