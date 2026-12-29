package app

import (
	"context"
	"os"
	"path/filepath"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	"github.com/Nwflower/reims-go/internal/tray"
)

func (a *App) startTray() {
	a.mu.Lock()
	shuttingDown := a.shell.shuttingDown
	a.mu.Unlock()
	if shuttingDown {
		return
	}
	mgr, err := tray.Start(a.shell.trayIcon, "Reims-Go", tray.Callbacks{
		OnShow:    func() { a.showMainWindow() },
		OnSuspend: a.shell.core.OnSuspend, OnResume: a.shell.core.OnResume,
		OnNewVM: func() {
			a.showMainWindow()
			a.emit("reims:tray-new-vm")
		},
		OnVMAction: a.trayVMAction,
		OnQuit:     a.QuitApp,
		GetSnapshot: func() tray.Snapshot {
			cfgCopy := a.runtimeConfig()
			a.mu.Lock()
			loc := cfgCopy.Locale
			cached := append([]driver.VMListItem(nil), a.vm.lastVMs...)
			transitions := make(map[string]string, len(a.vm.transitions))
			for k, v := range a.vm.transitions {
				transitions[k] = v
			}
			a.mu.Unlock()
			canSuspend := false
			if active, err := rt.ResolveActive(&cfgCopy); err == nil && active != nil {
				canSuspend = active.Manifest.HasCapability("vm-suspend")
			}
			if len(cached) == 0 {
				if vms, err := a.listVMsInternal(context.Background()); err == nil {
					cached = vms
				}
			}
			effLoc := i18n.EffectiveLocale(loc)
			activeSessions := map[string]AgentSessionView{}
			for _, s := range a.activeAgentSessions() {
				activeSessions[s.VMKey] = s
			}
			items := make([]tray.VMItem, 0, len(cached))
			for _, vm := range cached {
				key := vmKeyForDriver(vm.DriverID, vm.Name)
				state := vm.State
				if t := transitions[key]; t != "" {
					state = t
				}
				// Read the display label directly from the VM folder to avoid spawning
				// a runtime query while the tray menu is opening.
				label := ""
				if vm.Dir != "" {
					if b, err := os.ReadFile(filepath.Join(vm.Dir, vmNoteFileName)); err == nil {
						label = sanitizeVMNote(string(b))
					}
				}
				item := tray.VMItem{DriverID: vm.DriverID, Name: vm.Name, Label: label, State: state, Headless: vm.Headless}
				if sess, ok := activeSessions[key]; ok {
					item.HasRemoteControl = true
					item.RemoteControlLabel = a.sessionBannerText(effLoc, sess)
				}
				items = append(items, item)
			}
			return tray.Snapshot{
				Locale:     i18n.EffectiveLocale(loc),
				CanSuspend: canSuspend,
				VMs:        items,
			}
		},
	})
	if err != nil {
		a.emitLog("app", "Warning: system tray unavailable: "+err.Error())
		return
	}
	a.mu.Lock()
	if a.shell.shuttingDown {
		a.mu.Unlock()
		mgr.Close()
		return
	}
	prev := a.shell.trayMgr
	a.shell.trayMgr = mgr
	a.mu.Unlock()
	if prev != nil && prev != mgr {
		prev.Close()
	}
}

// Runs a command picked from the tray menu. Because the main window may be
// hidden, failures and copied screenshots are reported via tray notifications.
func (a *App) trayVMAction(driverID, name string, act tray.Action) {
	a.mu.Lock()
	rawLoc := a.cfg.Locale
	tm := a.shell.trayMgr
	a.mu.Unlock()
	loc := i18n.EffectiveLocale(rawLoc)
	vars := i18n.Vars{"name": name}
	var err error
	var failTitle string
	switch act {
	case tray.ActStart:
		err, failTitle = a.StartVM(driverID, name), i18n.M(loc, "tray.notify.start_fail", vars)
	case tray.ActSuspend:
		err, failTitle = a.SuspendVM(driverID, name), i18n.M(loc, "tray.notify.suspend_fail", vars)
	case tray.ActResume:
		err, failTitle = a.ResumeVM(driverID, name), i18n.M(loc, "tray.notify.resume_fail", vars)
	case tray.ActDiscardSuspend:
		a.showMainWindow()
		a.emit("reims:tray-discard-suspend", name)
	case tray.ActStop:
		err, failTitle = a.StopVM(driverID, name, false), i18n.M(loc, "tray.notify.stop_fail", vars)
	case tray.ActForceStop:
		err, failTitle = a.StopVM(driverID, name, true), i18n.M(loc, "tray.notify.force_stop_fail", vars)
	case tray.ActRestart:
		err, failTitle = a.RestartVM(driverID, name), i18n.M(loc, "tray.notify.restart_fail", vars)
	case tray.ActShowWindow:
		err, failTitle = a.FocusVMWindow(driverID, name), i18n.M(loc, "tray.notify.focus_fail", vars)
	case tray.ActToggleFullscreen:
		_, err = a.ToggleVMFullscreen(driverID, name)
		failTitle = i18n.M(loc, "tray.notify.fullscreen_fail", vars)
	case tray.ActScreenshot:
		if err = a.CopyVMScreenshot(driverID, name); err == nil && tm != nil {
			tm.Notify(i18n.T(loc, "tray.notify.screenshot_ok"), name, false)
		}
		failTitle = i18n.M(loc, "tray.notify.screenshot_fail", vars)
	case tray.ActSharedFolder:
		err, failTitle = a.OpenSharedFolder(name), i18n.T(loc, "tray.notify.shared_fail")
	case tray.ActOpenInApp:
		a.showMainWindow()
		a.emit("reims:tray-select-vm", name)
	case tray.ActStopRemoteControl:
		err = a.StopAgentSession(driverID, name)
	}
	if err != nil {
		a.emitVMLog(name, failTitle+": "+err.Error())
		if tm != nil {
			tm.Notify(failTitle, err.Error(), true)
		}
	}
}
