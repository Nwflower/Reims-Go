package app

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/appwindow"
	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/dataroot"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/guesttools"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	vmlifecycle "github.com/Nwflower/reims-go/internal/lifecycle"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	hostsvc "github.com/Nwflower/reims-go/internal/service/host"
	"github.com/Nwflower/reims-go/internal/uihost"
	"github.com/Nwflower/reims-go/internal/version"
)

func (a *App) OpenWindowsSecurityExclusions() error {
	a.emitLog("host", "Opening Windows Security settings...")
	return host.OpenWindowsSecurityExclusions()
}

func (a *App) GetDefenderExclusionCommand() string {
	if !host.Platform().Defender {
		return ""
	}
	a.mu.Lock()
	dataRoot := a.cfg.DataRoot
	a.mu.Unlock()
	return host.DefenderExclusionCommand(dataRoot)
}

// VMListItem augments the driver inventory for the window only. These fields
// are read-only host metadata and never participate in driver polling.
type VMListItem struct {
	driver.VMListItem
	Note         string `json:"note,omitempty"`
	MacOSVersion string `json:"macos_version,omitempty"`
}

type AppState struct {
	QuitMode          string                     `json:"quit_mode,omitempty"`
	Config            *config.Config             `json:"config"`
	Host              host.Report                `json:"host"`
	Optimizations     []host.Optimization        `json:"optimizations"`
	Runtimes          []rt.Installed             `json:"runtimes"`
	ActiveRuntime     *rt.Installed              `json:"active_runtime,omitempty"`
	FyRun             hostsvc.FyRunStatus        `json:"fyrun"`
	CanSuspend        bool                       `json:"can_suspend"`
	VMs               []VMListItem               `json:"vms"`
	VMListError       string                     `json:"vm_list_error,omitempty"`
	VMsLoading        bool                       `json:"vms_loading,omitempty"` // drivers are still starting: VMs is not the answer yet
	Transitions       map[string]string          `json:"transitions"`
	PendingChanges    map[string][]PendingChange `json:"pending_changes"`
	ActiveGuides      []string                   `json:"active_guides,omitempty"`
	AgentSessions     []AgentSessionView         `json:"agent_sessions,omitempty"`
	ProvisionReadyVMs []string                   `json:"provision_ready_vms,omitempty"`
	// InstallGuideEnabled reports whether the VM-window install guide service is active.
	InstallGuideEnabled bool `json:"install_guide_enabled,omitempty"`
	// NeedsSetup is true on first launch, until a data folder is chosen (setup.go).
	NeedsSetup bool `json:"needs_setup"`
	// DataRoot says how the data folder opened; read_only means the app shows
	// the read-only screen instead of the workspace (dataroot_flow.go).
	DataRoot            dataroot.Status `json:"data_root_status"`
	DataRootMessage     string          `json:"data_root_message,omitempty"` // why it is read-only, localized
	AppVersion          string          `json:"app_version"`
	CurrentAgentVersion int             `json:"current_agent_version"`
	SafeMode            bool            `json:"safe_mode,omitempty"`
	PluginCrashDetected bool            `json:"plugin_crash_detected,omitempty"`
	DetectedLocale      string          `json:"detected_locale,omitempty"`
	EffectiveLocale     string          `json:"effective_locale,omitempty"`
	MissingFontHint     string          `json:"missing_font_hint,omitempty"`

	RuntimeCaptureSupported bool `json:"runtime_capture_supported"`
}

type rebootWatcherEntry struct {
	id     uint64
	cancel context.CancelFunc
}

func vmKey(name string) string { return driver.NewVMRef("", name).Key() }

func vmKeyForDriver(driverID, name string) string { return driver.NewVMRef(driverID, name).Key() }

func vmNameFromKey(key string) string {
	if ref, ok := driver.ParseVMRef(key); ok {
		return ref.Name
	}
	return key
}

type App struct {
	ctx         context.Context
	ui          uihost.Connection
	mu          sync.Mutex
	configMu    sync.Mutex // serializes config writes and data root changes
	selectionMu sync.Mutex // keeps a GUI selection in its data root across UAC
	cfg         *config.Config
	root        dataroot.Status
	needsSetup  bool
	pluginGeneration
	driverRouter *driver.Router
	vmStateTable *driver.StateTable
	lifecycleSvc *vmlifecycle.Service
	guestTools   *guesttools.Server
	pollWake     chan struct{} // wakePoll: run pollVMs now instead of at its next tick

	hostAPI  HostAPIService
	tasks    taskController
	updates  updateCacheController
	vm       vmInventoryController
	net      vmNetworkController
	display  displayInputController
	confirm  confirmController
	sessions agentSessionController
	obs      observabilityController
	shell    desktopShellController
}

// CoreCallbacks are set once before startup by a split-process desktop.
type CoreCallbacks struct {
	EnsureUI            func() error
	Quit                func()
	OnSuspend, OnResume func()
	AcquireVMMutation   func(string, string) (func(), error)
	Events              uihost.UIHost
}

type Lifecycle struct {
	Core                   *CoreCallbacks
	BindContext            func(context.Context)
	WaitRoot               func(context.Context) bool
	AttachUI               func(uihost.UIHost) *uihost.Session
	DataRoot               func() string
	NativeActive           func() bool
	DrainForUpdate         func() (<-chan struct{}, error)
	ResumeAfterUpdate      func()
	OnStartup              func(context.Context)
	OnBeforeClose          func(context.Context) bool
	OnShutdown             func(context.Context)
	OnSecondInstanceLaunch func(uihost.SecondInstanceEvent) error
	DetachUI               func()
	OnSuspend              func()
	OnResume               func()
}

func New(trayIcon []byte, launch appwindow.WindowArgs, hosts ...uihost.UIHost) (*App, Lifecycle) {
	i18n.SetDetailRedactor(host.RedactText)
	cfg, needsSetup, err := config.Resolve()
	launchPrevDataRoot := ""
	if launch.DataRoot != "" {
		cfg, err = config.Load(filepath.Join(launch.DataRoot, "reims-go.json"))
		if err != nil {
			cfg = config.Default()
		} else if cfg.DataRoot != "" && !dataroot.SamePath(cfg.DataRoot, launch.DataRoot) {
			launchPrevDataRoot = cfg.DataRoot
		}
		cfg.DataRoot = launch.DataRoot
		needsSetup = false
	} else if err != nil {
		cfg = config.Default()
	}
	a := &App{
		cfg:        cfg,
		needsSetup: needsSetup,
		pollWake:   make(chan struct{}, 1),
		vm: vmInventoryController{
			transitions:    make(map[string]string),
			pendingChanges: make(map[string][]PendingChange),
			rebootWatchers: make(map[string]rebootWatcherEntry),
			procSamples:    make(map[string]host.ProcessSample),
		},
		display: displayInputController{
			displayHost: vmDisplayHost{displays: host.ConnectedDisplays, move: host.MoveProcessWindowToDisplay},
		},
		shell: desktopShellController{
			launch:             launch,
			launchPrevDataRoot: launchPrevDataRoot,
			trayIcon:           trayIcon,
			uiHealth:           uiHealthState{windowHidden: launch.Background},
		},
	}
	a.vm.dirs.Wake = a.wakePoll
	a.hostAPI.app = a
	a.hostAPI.pluginFiles = make(map[string]pluginFileGrant)
	a.syncGitHubMirrorLocked()
	// Only a bound desktop promises to open a root. Standalone callers of
	// New can inspect state without ever starting a desktop.
	bind := func(ctx context.Context) {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.ctx = ctx
		if a.shell.startup == nil {
			a.shell.startup = hostsvc.NewStartup()
		}
	}
	shutdown := a.shutdown
	if len(hosts) > 0 {
		// Wails may dispatch bindings before its asynchronous OnStartup.
		// The real Wails context replaces this provisional one on startup.
		ctx, cancel := context.WithCancel(context.Background())
		bind(ctx)
		shutdown = func(ctx context.Context) { cancel(); a.shutdown(ctx) }
	}
	attach := func(h uihost.UIHost) *uihost.Session {
		ctx := a.baseCtx()
		attachUI(a, ctx, h)
		a.bindGuideEvents()
		a.startUIHealthWatchdog(ctx)
		return a.ui.Current()
	}
	return a, Lifecycle{
		Core: &a.shell.core, DataRoot: a.currentDataRoot,
		BindContext: bind,
		WaitRoot: func(ctx context.Context) bool {
			a.mu.Lock()
			startup := a.shell.startup
			a.mu.Unlock()
			return startup.WaitRoot(ctx)
		},
		NativeActive:   func() bool { a.mu.Lock(); defer a.mu.Unlock(); return a.shell.quitMode == nativeHandoff },
		DrainForUpdate: a.drainForUpdate, ResumeAfterUpdate: a.resumeAfterUpdate,
		OnStartup: func(ctx context.Context) {
			bind(ctx)
			if len(hosts) > 0 {
				attach(hosts[0])
			}
			a.startup(ctx)
		},
		AttachUI:               attach,
		DetachUI:               a.ui.DetachUI,
		OnBeforeClose:          a.beforeClose,
		OnShutdown:             shutdown,
		OnSecondInstanceLaunch: a.onSecondInstance,
		OnSuspend:              a.onSystemSuspend,
		OnResume:               a.onSystemResume,
	}
}

func (a *App) startup(ctx context.Context) {
	pollCtx, cancel := context.WithCancel(ctx)
	a.mu.Lock()
	a.vm.stopPoll = cancel
	needsSetup := a.needsSetup
	a.mu.Unlock()
	// Before first-run setup there is no chosen folder to open; CompleteSetup
	// opens the one the user picks and starts plugins then.
	if !needsSetup {
		a.openDataRoot()
	}
	a.shell.startup.RootOpened()
	if ctx.Err() != nil {
		a.shell.startup.Finish()
		return
	}
	a.startTray()
	a.initPlugins()
	a.shell.startup.Finish()
	if ctx.Err() != nil {
		return
	}
	a.emitStateChanged() // the poller stays silent when there are no VMs
	a.syncFullscreenHotkeyTargets()
	a.syncAspectLockTargets()
	// Without a plugin manager, run the IME bridge and Guest Tools directly.
	// With one, their plugins own them, and a plugin switched off stays off.
	a.mu.Lock()
	pluginsUp := a.pluginMgr != nil
	a.mu.Unlock()
	if !pluginsUp {
		a.startIMEBridge()
		if a.dataRootUsable() {
			go a.registerExistingGuestTools(pollCtx)
			go a.registerExistingPacketBridges(pollCtx)
		}
	}
	go a.finishAppUpdate()
	go a.pollVMs(pollCtx)
	a.afterStartup()
}

func (a *App) startIMEBridge() {
	a.mu.Lock()
	shuttingDown := a.shell.shuttingDown
	a.mu.Unlock()
	if shuttingDown {
		return
	}
	bridge, err := host.StartIMEBridge(func(target host.IMETarget, text string) {
		go a.injectRemoteText(target.VMName, target.VMDir, text)
	})
	if err != nil {
		a.emitLog("app", "Remote IME hook unavailable: "+err.Error())
		return
	}
	a.mu.Lock()
	if a.shell.shuttingDown {
		a.mu.Unlock()
		bridge.Close()
		return
	}
	prev := a.shell.imeBridge
	a.shell.imeBridge = bridge
	a.mu.Unlock()
	if prev != nil && prev != bridge {
		prev.Close()
	}
}

func (a *App) beforeClose(ctx context.Context) bool {
	ui := a.ui.CloseSession(ctx)
	if ctx.Err() != nil || (ui != nil && !ui.IsAlive()) {
		return true
	}
	a.mu.Lock()
	allow := a.shell.allowQuit
	quitting := a.shell.quitMode != "" || a.shell.migratingData
	toTray := a.cfg.ShouldMinimizeToTray()
	hasTray := a.shell.trayMgr != nil
	a.mu.Unlock()
	if allow {
		return false
	}
	if quitting {
		return true
	}
	if toTray && hasTray {
		if a.ui.Commit(ui.Generation(), func() { a.setWindowHidden(true) }) == nil {
			ui.WindowHide()
		}
		return true
	}
	if a.tasks.mgr.hasRunningDownload() || a.tasks.mgr.hasRunningRestore() {
		// Closing now would abort a download or restore: ask first. The window's
		// confirmation calls QuitApp, which lets the next close through.
		emitUI(ui, "reims:confirm-close-downloads", true)
		return true
	}
	return false
}

func (a *App) shutdown(ctx context.Context) {
	// Step 1: Stop intake, mark shutting down, and cancel any in-flight plugin
	// initialization BEFORE acquiring pluginLifecycleMu so a stuck driver RPC
	// during init can never wedge shutdown.
	a.mu.Lock()
	a.shell.shuttingDown = true
	if release := a.shell.releaseUpdate; release != nil {
		defer release()
	}
	a.display.inputShuttingDown = true
	stopPoll := a.vm.stopPoll
	a.vm.stopPoll = nil
	active := a.pluginGeneration
	var initializing pluginGeneration
	if a.shell.initializing != nil {
		initializing = *a.shell.initializing
	}
	a.shell.finishReloadLocked()
	a.mu.Unlock()
	a.vm.dirs.Close()
	a.ui.DetachUI()
	a.shell.appleVZProbe.Invalidate(true)
	if stopPoll != nil {
		stopPoll()
	}
	active.cancel()
	initializing.cancel()
	if initializing.pluginMgr != nil {
		// Stop sidecar supervisors without taking registry.reconcileMu so a
		// sidecar RPC blocked inside Reconcile/startup recovery unblocks
		// immediately instead of deadlocking shutdown.
		initializing.pluginMgr.StopSupervisors()
	}

	// Step 2: Drain and close the control server before shutting down plugins
	// (without holding App.mu or configMu).
	a.stopPluginControlServer()

	// Step 3: Cancel pending tasks, confirmations, agent sessions, and watchers.
	a.tasks.mgr.cancelAll()
	a.cancelPendingElevations()
	a.cancelPendingConfirmations()
	a.closeAgentSessions(true)
	a.stopAllVMMonitors()
	a.mu.Lock()
	for key, entry := range a.vm.installSupervisors {
		entry.cancel()
		delete(a.vm.installSupervisors, key)
	}
	for key, entry := range a.vm.rebootWatchers {
		entry.cancel()
		delete(a.vm.rebootWatchers, key)
	}
	a.mu.Unlock()

	// Step 4: Tear down host infrastructure cleanly.
	a.display.fullscreenHotkey.Close()
	a.display.aspectLock.Close()
	a.shutdownPlugins()
	a.hostAPI.closeFallbackComputerUse()
	a.closePacketBridges()
	a.mu.Lock()
	gt := a.guestTools
	ib := a.shell.imeBridge
	tm := a.shell.trayMgr
	a.guestTools = nil
	a.shell.imeBridge = nil
	a.shell.trayMgr = nil
	a.mu.Unlock()
	if ib != nil {
		ib.Close()
	}
	if tm != nil {
		tm.Close()
	}
	if gt != nil {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = gt.Close(shutCtx)
		cancel()
	}
	a.releaseVMTyping("")
}

func (a *App) emitVMLog(name, line string) { a.emitLog(vmKey(name), line) }

func (a *App) emitLog(source, line string) {
	redacted := host.RedactLine(line)
	ts := time.Now().Format("15:04:05")
	a.mu.Lock()
	a.obs.recentLogs = append(a.obs.recentLogs, fmt.Sprintf("%s [%s] %s", ts, source, redacted))
	if len(a.obs.recentLogs) > 1000 {
		a.obs.recentLogs = a.obs.recentLogs[len(a.obs.recentLogs)-1000:]
	}
	for _, c := range a.obs.logCaptures[source] {
		c.add(redacted)
	}
	a.mu.Unlock()
	a.emit("reims:log", map[string]string{
		"ts":     ts,
		"source": source,
		"line":   redacted,
	})
}

func (a *App) GetState() AppState { return a.stateWith(a.inspectHost) }

func (a *App) stateWith(inspect hostInspector) AppState {
	a.mu.Lock()
	startup, ctx := a.shell.startup, a.baseCtxLocked()
	a.mu.Unlock()
	if !startup.WaitRoot(ctx) {
		return AppState{Config: &config.Config{}, DataRoot: dataroot.Status{ReadOnly: true, Reason: dataroot.ReasonBusy}}
	}
	a.ui.Current().NoteAlive()
	cfgCopy := a.runtimeConfig()
	a.mu.Lock()
	trCopy := make(map[string]string, len(a.vm.transitions))
	maps.Copy(trCopy, a.vm.transitions)
	pcCopy := make(map[string][]PendingChange, len(a.vm.pendingChanges))
	for k, v := range a.vm.pendingChanges {
		pcCopy[k] = append([]PendingChange(nil), v...)
	}
	needsSetup := a.needsSetup
	migrating := a.shell.migratingData
	var vms []driver.VMListItem
	if migrating {
		vms = append(vms, a.vm.lastVMs...)
	}
	rootStatus := a.root
	a.mu.Unlock()

	snapshot := inspect(&cfgCopy, rootStatus)
	rep := snapshot.Host
	if rep.Capabilities.HypervisorBoot && (needsSetup || rootStatus.ReadOnly) {
		rep.PendingHypervisorBoot = host.ReadPendingHypervisorBoot("", rep.WHPX)
	}
	runtimes := snapshot.Runtimes
	active := snapshot.ActiveRuntime
	if fyRunMacOSHost() && snapshot.FyRun.Runtime != nil {
		active = snapshot.FyRun.Runtime
		rep.Capabilities.Runner = snapshot.FyRun.State
		if !snapshot.FyRun.MacOSQ35 && rep.Capabilities.Runner == host.Ready {
			rep.Capabilities.Runner = host.NotReady
		}
	}
	// Reuse the poller's list instead of running another `reims-ctl list` per refresh.
	var listError string
	listable := !needsSetup && !rootStatus.ReadOnly && !migrating
	vmsLoading := listable && rep.Probing // listing may wait on drivers
	if listable && !rep.Probing {
		var err error
		vms, err = a.polledVMs(context.Background())
		if vmsLoading = a.driversStarting(err); err != nil && !vmsLoading {
			listError = host.RedactText(err.Error())
		}
	}

	opts := a.evaluateOptimizations(rep)

	mgr := a.currentPlugins().pluginMgr
	safeMode := a.shell.launch.SafeMode
	crashDetected := false
	if mgr != nil {
		safeMode = mgr.SafeMode()
		crashDetected = mgr.CrashDetected()
	}

	guideMgr := a.getInstallGuideManager()
	installGuideEnabled := guideMgr != nil
	var activeGuides []string
	if guideMgr != nil {
		activeGuides = guideMgr.ActiveNames()
	}

	a.mu.Lock()
	quitMode := a.shell.quitMode
	a.mu.Unlock()
	return AppState{
		QuitMode:            quitMode,
		Config:              &cfgCopy,
		Host:                rep,
		Optimizations:       opts,
		Runtimes:            runtimes,
		ActiveRuntime:       active,
		FyRun:               snapshot.FyRun,
		CanSuspend:          rep.Capabilities.WindowsRuntime && active != nil && (active.Manifest.HasCapability("vm-suspend") || snapshot.FyRun.MacOSQ35),
		VMs:                 stateVMs(vms, migrating),
		VMListError:         listError,
		VMsLoading:          vmsLoading,
		Transitions:         trCopy,
		PendingChanges:      pcCopy,
		ActiveGuides:        activeGuides,
		AgentSessions:       a.activeAgentSessions(),
		ProvisionReadyVMs:   a.provisionReadyVMKeys(),
		InstallGuideEnabled: installGuideEnabled,
		NeedsSetup:          needsSetup,
		DataRoot:            rootStatus,
		DataRootMessage:     dataRootMessage(i18n.EffectiveLocale(cfgCopy.Locale), rootStatus),
		AppVersion:          version.Version,
		CurrentAgentVersion: guesttools.CurrentAgentVersion,
		SafeMode:            safeMode,
		PluginCrashDetected: crashDetected,
		DetectedLocale:      string(i18n.DetectOSLocaleTag()),
		EffectiveLocale:     string(i18n.EffectiveLocale(cfgCopy.Locale)),
		MissingFontHint:     host.CheckMissingLocaleFontsForUI(string(i18n.EffectiveLocale(cfgCopy.Locale)), i18n.EffectiveLocale(cfgCopy.Locale)),

		RuntimeCaptureSupported: rep.Capabilities.WindowsRuntime && !needsSetup && !rootStatus.ReadOnly && !migrating && active != nil && runtimeAllowsCapture(*active),
	}
}

func (a *App) SetLocale(raw string) error {
	if err := a.setPreference(func(cfg *config.Config) { cfg.Locale = i18n.ParsePreference(raw) }); err != nil {
		return err
	}
	a.mu.Lock()
	eff := i18n.EffectiveLocale(a.cfg.Locale)
	mgr := a.pluginMgr
	a.mu.Unlock()
	if mgr != nil {
		mgr.NotifyLocaleChanged(eff)
	}
	a.emitStateChanged()
	return nil
}

func (a *App) SetAutoPinPCores(enabled bool) error {
	if !host.Platform().PerformanceCores {
		return errors.ErrUnsupported
	}
	return a.setPreference(func(cfg *config.Config) { cfg.AutoPinPCores = enabled })
}

func (a *App) SetMinimizeToTray(enabled bool) error {
	return a.setPreference(func(cfg *config.Config) { cfg.MinimizeToTray = &enabled })
}

// SetAgentTakeoverPauseSec updates how long Agent input pauses after physical
// keyboard/mouse takeover on a VM window (0 = pause until manual Resume).
func (a *App) SetAgentTakeoverPauseSec(seconds int) error {
	if seconds < 0 {
		return a.setPreference(func(cfg *config.Config) { cfg.AgentTakeoverPauseSec = nil })
	}
	v := min(seconds, 300)
	return a.setPreference(func(cfg *config.Config) { cfg.AgentTakeoverPauseSec = &v })
}

func (a *App) showMainWindow() error {
	if ensure := a.shell.core.EnsureUI; ensure != nil {
		if err := ensure(); err != nil {
			return err
		}
	}
	return showWindow(a, a.ui.Current())
}
func showWindow(a *App, ui *uihost.Session) error {
	if err := ui.WindowShow(); err != nil {
		return err
	}
	a.setWindowHidden(false)
	ui.ScheduleProbe(watchdog(a, ui), "window restore", 1500*time.Millisecond)
	return nil
}

// RequestClose handles the custom titlebar close button: hides to system tray
// when MinimizeToTray is enabled, or quits the application otherwise.
func (a *App) RequestClose() {
	_ = a.ui.Current().Quit() // beforeClose applies the window-close preference.
}

func (a *App) PickDirectory(title string) (string, error) {
	return a.ui.Current().OpenDirectoryDialog(uihost.OpenDialogOptions{Title: title})
}

func (a *App) PickFile(title, pattern string) (string, error) {
	return a.ui.Current().OpenFileDialog(uihost.OpenDialogOptions{Title: title, Filters: uihost.Filters(pattern)})
}

// Opens Windows Performance Options as administrator (one UAC prompt) for the
// processor scheduling choice. Declining the prompt is not an error.
func (a *App) OpenProcessorScheduling() error {
	a.emitLog("host", "Requesting Windows UAC to open Performance Options (processor scheduling)...")
	err := host.OpenPerformanceOptionsElevated()
	if errors.Is(err, host.ErrElevationDeclined) {
		a.emitLog("host", "UAC prompt declined; Performance Options not opened")
		return nil
	}
	return err
}
