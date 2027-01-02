package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/dataroot"
	"github.com/Nwflower/reims-go/internal/guesttools"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	hostsvc "github.com/Nwflower/reims-go/internal/service/host"
	"github.com/Nwflower/reims-go/internal/service/vmuse"
	"github.com/Nwflower/reims-go/internal/version"
)

// OpenDataRootFolder opens the active data folder in the host file manager.
func (a *App) OpenDataRootFolder() error {
	a.mu.Lock()
	dir := ""
	if a.cfg != nil {
		dir = strings.TrimSpace(a.cfg.DataRoot)
	}
	a.mu.Unlock()
	if dir == "" {
		return errors.New("data folder is not configured")
	}
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	return host.OpenFolder(dir)
}

// openDataRoot opens the current data folder (dataroot.Open: version check,
// migration under the folder lock) and records whether it may be written.
func (a *App) openDataRoot() dataroot.Status {
	a.mu.Lock()
	dir := a.cfg.DataRoot
	explicitLaunch := a.shell.launch.DataRoot != ""
	prevRoot := a.shell.launchPrevDataRoot
	a.shell.launchPrevDataRoot = ""
	a.mu.Unlock()
	st := dataroot.OpenContext(a.baseCtx(), dir, version.Version)
	a.mu.Lock()
	a.root = st
	a.syncClipboardStagingLocked()
	a.mu.Unlock()
	a.logDataRoot(st)
	// Older clients could save the new data folder while leaving its registry stale.
	// A registry explicitly shared outside the data folder still requires an explicit launch.
	if st.Writable() && (explicitLaunch || strings.TrimSpace(os.Getenv("REIMS_CTL_CONFIG_DIR")) == "") {
		if release, err := config.HoldRootSwitch("", dir); err == nil {
			a.relocateRegisteredVMs(dir, prevRoot)
			release()
		}
	}
	return st
}

func (a *App) logDataRoot(st dataroot.Status) {
	switch {
	case st.ReadOnly:
		msg := fmt.Sprintf("Data folder %s opened read-only (%s)", st.Dir, st.Reason)
		if st.Detail != "" {
			msg += ": " + st.Detail
		}
		a.emitLog("app", msg)
	case len(st.Migrated) > 0:
		a.emitLog("app", fmt.Sprintf("Data folder upgraded to layout v%d (%s)", st.Version, strings.Join(st.Migrated, ", ")))
	}
}

// dataRootUsable reports whether anything may read the data folder through
// reims-ctl or write to it: not before first-run setup has chosen a folder,
// and not while the folder is open read-only.
func (a *App) dataRootUsable() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.dataRootUsableLocked()
}

func (a *App) dataRootUsableLocked() bool {
	return a.shell.startup.RootReady() && !a.needsSetup && !a.root.ReadOnly && !a.shell.migratingData
}

// requireWritableDataRoot is the guard for bindings that change the data
// folder and can be reached without the main window, such as a VM start
// handed over from the CLI.
func (a *App) requireWritableDataRoot() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.requireWritableDataRootLocked()
}

func (a *App) requireWritableDataRootLocked() error {
	if !a.shell.startup.RootReady() || a.shell.migratingData {
		return config.MigrationBusy(a.cfg.Locale)
	}
	if a.needsSetup {
		return i18n.NewCodedError(i18n.EffectiveLocale(a.cfg.Locale), "E_DATAROOT_SETUP", "err.dataroot.needs_setup", nil, nil)
	}
	return dataroot.Error(i18n.EffectiveLocale(a.cfg.Locale), a.root)
}

// Fence the old plugins and detach their registry, including the manager-less fallback.
func advanceDataRootLocked(a *App, changed bool) *guesttools.Server {
	if !changed {
		return nil
	}
	a.shell.dataRootGen++
	a.hostAPI.traceRoot = vmuse.Default.AdvanceRoot(a.shell.dataRootGen)
	a.vm.lastVMsAt = time.Time{}
	a.vm.live = nil
	a.vm.details = nil
	a.beginPluginReloadLocked()
	old := a.guestTools
	a.guestTools = nil
	return old
}

func (a *App) publishDataRoot(cfg *config.Config, st dataroot.Status, relocate func()) error {
	a.mu.Lock()
	if a.shell.allowQuit || a.shell.quitMode != "" || a.vm.mutations != 0 {
		a.mu.Unlock()
		return config.ErrVMAdmissionFrozen
	}
	source, moving := a.cfg.DataRoot, a.shell.migratingData
	if a.needsSetup || a.root.ReadOnly {
		source = ""
	}
	a.shell.migratingData = true
	a.mu.Unlock()
	a.vm.dirs.Pause()
	defer func() { a.mu.Lock(); a.shell.migratingData = moving; a.mu.Unlock() }()
	release, err := config.HoldRootSwitch(source, cfg.DataRoot)
	if err != nil {
		return err
	}
	defer release()
	if err := rt.SavePreferences(cfg); err != nil {
		return err
	}
	if err := config.SaveLocation(cfg.DataRoot); err != nil {
		return err
	}
	a.mu.Lock()
	rootSwitched := a.needsSetup || a.cfg == nil || !dataroot.SamePath(a.cfg.DataRoot, cfg.DataRoot) || (a.root.ReadOnly && st.Writable())
	a.cfg = cfg
	a.needsSetup = false
	a.root = st
	old := advanceDataRootLocked(a, rootSwitched)
	a.syncGitHubMirrorLocked()
	if a.guestTools != nil {
		a.guestTools.SetHostDNSConfig(a.hostDNSConfigLocked())
	}
	a.syncClipboardStagingLocked()
	a.mu.Unlock()
	closeGuestTools(old)
	a.logDataRoot(st)
	if relocate != nil && st.Writable() {
		relocate()
	}
	return nil
}

func (a *App) setPreference(edit func(*config.Config)) error {
	a.configMu.Lock()
	defer a.configMu.Unlock()
	a.mu.Lock()
	cfg := *a.cfg
	setup := a.needsSetup
	err := a.requireWritableDataRootLocked()
	a.mu.Unlock()
	if err != nil && !setup {
		return err
	}
	edit(&cfg)
	if !setup {
		if err := rt.SavePreferences(&cfg); err != nil {
			return err
		}
	}
	a.mu.Lock()
	a.cfg = &cfg
	a.mu.Unlock()
	return nil
}

// Runtime policy may wait for UAC. Publish only its two fields over the
// current settings once the disk transaction has finished.
func (a *App) updateSelection(persist func(*config.Config) error) error {
	a.selectionMu.Lock()
	defer a.selectionMu.Unlock()
	a.mu.Lock()
	err := a.requireWritableDataRootLocked()
	cfg := *a.cfg
	a.mu.Unlock()
	if err != nil {
		return err
	}
	if err := persist(&cfg); err != nil {
		return err
	}
	a.configMu.Lock()
	defer a.configMu.Unlock()
	a.mu.Lock()
	latest := *a.cfg
	latest.ActiveRuntime, latest.QEMUASLR = cfg.ActiveRuntime, cfg.QEMUASLR
	a.cfg = &latest
	a.mu.Unlock()
	return nil
}

// runtimeConfig includes the last selection made by either the GUI or CLI.
func (a *App) runtimeConfig() config.Config {
	a.mu.Lock()
	if a.cfg == nil {
		a.mu.Unlock()
		return config.Config{}
	}
	cfg := *a.cfg
	usable := a.dataRootUsableLocked()
	a.mu.Unlock()
	if usable {
		if err := rt.RefreshSelection(&cfg); err != nil {
			a.emitLog("runtime", "Read runtime selection: "+err.Error())
		}
	}
	return cfg
}

// ReopenDataRoot opens the current data folder again: after another process
// finished upgrading it, after a failed upgrade, or with repair set, to rebuild
// a damaged version record on the user's request. When the folder becomes
// writable, the parts that were held back start.
func (a *App) ReopenDataRoot(repair bool) (dataroot.Status, error) {
	st, needReload, err := func() (dataroot.Status, bool, error) {
		a.selectionMu.Lock()
		defer a.selectionMu.Unlock()
		a.configMu.Lock()
		defer a.configMu.Unlock()
		a.mu.Lock()
		if !a.shell.startup.RootReady() || a.shell.migratingData {
			defer a.mu.Unlock()
			return dataroot.Status{ReadOnly: true, Reason: dataroot.ReasonBusy}, false, config.MigrationBusy(a.cfg.Locale)
		}
		if a.needsSetup {
			st := a.root
			a.mu.Unlock()
			return st, false, nil
		}
		dir := a.cfg.DataRoot
		wasReadOnly := a.root.ReadOnly
		a.mu.Unlock()

		var st dataroot.Status
		if repair {
			st = dataroot.Repair(dir, version.Version)
		} else {
			st = dataroot.Open(dir, version.Version)
		}
		a.mu.Lock()
		a.root = st
		old := advanceDataRootLocked(a, wasReadOnly && st.Writable())
		a.syncClipboardStagingLocked()
		a.mu.Unlock()
		closeGuestTools(old)
		a.logDataRoot(st)

		if wasReadOnly && st.Writable() {
			a.resetDataRootCaches()
			return st, true, nil
		}
		return st, false, nil
	}()
	if err != nil {
		return st, err
	}

	// Reload plugins and notify listeners only after selectionMu and configMu
	// are released so plugin activation callbacks can never deadlock on them.
	if needReload {
		a.reloadPlugins()
		a.wakePoll()
	}
	a.emitStateChanged()
	return st, nil
}

// dataRootMessage is the localized explanation the read-only screen shows,
// without the error code and raw detail (shown separately).
func dataRootMessage(loc i18n.Locale, st dataroot.Status) string {
	var ce *i18n.CodedError
	if errors.As(dataroot.Error(loc, st), &ce) {
		return ce.Summary(loc)
	}
	return ""
}

func (a *App) resetDataRootCaches() {
	a.mu.Lock()
	a.vm.lastVMs = nil
	a.vm.live = nil
	a.vm.details = nil
	a.vm.revision++
	a.display.nativeAspectLocks = nil
	a.display.aspectLockResolutions = nil
	a.vm.lastVMsAt = time.Time{}
	a.vm.lastVMListErr = nil
	a.vm.procSamples = make(map[string]host.ProcessSample)
	a.vm.guideRecheckVMs = nil
	a.vm.pendingGuideHandoffs = nil
	a.mu.Unlock()
	a.hostAPISvc().ResetPluginFiles()
	a.resetVMActivity()
	a.cancelPluginTasks("")
}

// copyUserPreferences carries every non-folder-scoped user setting into a fresh
// data-root config so switching folders never silently resets user preferences.
func copyUserPreferences(dst *config.Config, src config.Config) {
	dataRoot := dst.DataRoot
	activeRuntime := dst.ActiveRuntime
	qemuASLR := dst.QEMUASLR
	*dst = src
	dst.DataRoot = dataRoot
	dst.ActiveRuntime = activeRuntime
	dst.QEMUASLR = qemuASLR
}

func (a *App) SetDataRoot(dir string) error {
	return a.setDataRoot(dir, host.SyncQEMUASLR)
}

func (a *App) checkDataRootSwitch(loc i18n.Locale, ignoreTaskID string) error {
	a.mu.Lock()
	if a.shell.allowQuit || a.shell.quitMode != "" || a.vm.mutations != 0 {
		a.mu.Unlock()
		return config.ErrVMAdmissionFrozen
	}
	source := a.cfg.DataRoot
	for _, v := range a.vm.lastVMs {
		if v.State == "running" || v.State == "starting" || v.State == "stopping" || v.State == "suspending" || v.State == "resuming" {
			a.mu.Unlock()
			return i18n.NewCodedError(loc, "E_DATAROOT_BUSY_VMS", "err.dataroot.busy_vms", nil, nil)
		}
	}
	for _, tr := range a.vm.transitions {
		if tr != "" {
			a.mu.Unlock()
			return i18n.NewCodedError(loc, "E_DATAROOT_BUSY_VMS", "err.dataroot.busy_vms", nil, nil)
		}
	}
	a.mu.Unlock()
	if err := config.CheckRootSwitch(source); err != nil {
		return err
	}
	if a.hostTaskRunning(ignoreTaskID) {
		return i18n.NewCodedError(loc, "E_DATAROOT_BUSY_TASKS", "err.dataroot.busy_tasks", nil, nil)
	}
	return nil
}

func (a *App) setDataRoot(dir string, syncPolicy func(context.Context, string, string) error) error {
	return selectDataRoot(a, dir, syncPolicy, false)
}

func selectDataRoot(a *App, dir string, syncPolicy func(context.Context, string, string) error, initial bool) error {
	defer a.vm.dirs.Refresh(a.dataRootUsable, a.currentDataRoot)
	rootChanged, err := func() (rootChanged bool, err error) {
		a.selectionMu.Lock()
		defer a.selectionMu.Unlock()
		a.mu.Lock()
		prev := *a.cfg
		wasReadOnly, setup, moving := a.root.ReadOnly, a.needsSetup, !a.shell.startup.RootReady() || a.shell.migratingData
		a.mu.Unlock()
		if moving {
			return false, config.MigrationBusy(prev.Locale)
		}
		if initial && !setup {
			return false, errors.New("initial setup is already complete")
		}
		loc := i18n.EffectiveLocale(prev.Locale)
		if err := a.checkDataRootSwitch(loc, ""); err != nil {
			return false, err
		}
		dir = strings.TrimSpace(dir)
		if dir != "" {
			dir = filepath.Clean(dir)
		}
		if err := hostsvc.ValidateDataRoot(dir, loc); err != nil {
			return false, err
		}
		// Check (and if needed upgrade) the target before writing anything into it.
		if err := config.CheckRootSwitch(dir); err != nil {
			return false, err
		}
		if st := dataroot.Open(dir, version.Version); st.ReadOnly {
			return false, dataroot.Error(loc, st)
		}

		target := config.Config{DataRoot: dir}
		if err := target.EnsureDirs(); err != nil {
			return false, err
		}
		if err := hostsvc.CheckWritable(dir); err != nil {
			return false, err
		}
		st := dataroot.Open(dir, version.Version)
		if st.ReadOnly {
			return false, dataroot.Error(loc, st)
		}
		ctx := a.baseCtx()
		changed := !dataroot.SamePath(prev.DataRoot, dir)
		source := ""
		if changed && !setup && !wasReadOnly {
			if _, err := os.Stat(prev.DataRoot); err == nil {
				source = prev.RuntimesDir()
			} else if !errors.Is(err, os.ErrNotExist) {
				return false, err
			}
		}
		release, err := hostsvc.LockDataRootSelections(ctx, source, target.RuntimesDir())
		if err != nil {
			return false, err
		}
		defer release()
		if changed && !setup && !wasReadOnly {
			if err := rt.RefreshSelection(&prev); err != nil {
				// A damaged source config must still allow switching to a healthy folder.
				a.emitLog("runtime", "Read previous runtime selection: "+err.Error())
			}
		}
		cfgPath := filepath.Join(dir, "reims-go.json")
		nextCfg, err := config.LoadExisting(cfgPath)
		fresh := errors.Is(err, os.ErrNotExist)
		recordedOldRoot := ""
		if fresh {
			nextCfg = config.Default()
			nextCfg.Locale = prev.Locale
			nextCfg.QEMUASLR = prev.QEMUASLR
		} else if err != nil {
			return false, fmt.Errorf("read %s: %w", cfgPath, err)
		} else {
			recordedOldRoot = nextCfg.DataRoot
		}
		if !setup && (recordedOldRoot == "" || dataroot.SamePath(recordedOldRoot, dir)) {
			recordedOldRoot = prev.DataRoot
		}
		nextCfg.DataRoot = dir
		if changed && !setup {
			restore, policyErr := a.moveDataRootASLR(ctx, &prev, nextCfg, fresh, syncPolicy)
			if policyErr != nil {
				return false, policyErr
			}
			defer func() {
				if err != nil {
					err = errors.Join(err, restore())
				}
			}()
		}
		a.configMu.Lock()
		defer a.configMu.Unlock()
		if err := a.checkDataRootSwitch(loc, ""); err != nil {
			return false, err
		}
		if fresh {
			// Keep preference edits made while Windows was asking for consent.
			a.mu.Lock()
			cur := *a.cfg
			a.mu.Unlock()
			if setup {
				nextCfg.Locale = cur.Locale
			} else {
				copyUserPreferences(nextCfg, cur)
			}
		} else {
			// Preserve independent preference saves in the destination during UAC.
			nextCfg, err = config.LoadExisting(cfgPath)
			if err != nil {
				return false, err
			}
			nextCfg.DataRoot = dir
		}
		if err := a.publishDataRoot(nextCfg, st, func() { a.relocateRegisteredVMs(dir, recordedOldRoot) }); err != nil {
			return false, err
		}

		// Leaving a read-only folder starts the plugins and polling it held back,
		// even when the user picked the same folder again after fixing it.
		rootChanged = setup || changed || wasReadOnly
		if rootChanged {
			a.resetDataRootCaches()
		}
		return rootChanged, nil
	}()
	if err != nil {
		return err
	}

	// Sync input hooks and reload plugins after selectionMu, configMu, and OS
	// selection file locks have all been released.
	a.syncFullscreenHotkeyTargets()
	a.syncAspectLockTargets()
	if rootChanged {
		a.reloadPlugins()
		a.wakePoll()
		a.emitStateChanged()
	}
	return nil
}
