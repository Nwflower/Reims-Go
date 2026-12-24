package plugin

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/downloader"
	"github.com/Nwflower/reims-go/internal/i18n"
)

// Activator runs when a plugin transitions to active; all side effects must be
// attached to scope so they are cleanly rolled back on failure or disable.
type Activator func(ctx context.Context, scope *Scope) error

// InUseChecker checks whether a plugin (e.g. a guest driver or runtime provider)
// is currently referenced by any VM. Returning a non-nil error is treated as
// "in use" (fail-closed, §4.1).
type InUseChecker func(pluginID string) (inUse bool, reason string, err error)

// PluginDef defines a compiled-in builtin or external/bundled plugin registered
// in the unified Registry (§3.1, §4.1).
type PluginDef struct {
	Manifest   Manifest
	Source     SourceKind
	Trust      TrustLevel
	InstallDir string
	EntryPath  string
	EntryHash  string
	LogPath    string
	Removable  bool
	Activate   Activator
	// Desired controls whether Reconcile wants this plugin active.
	Desired bool
	// ApprovedPermissions records permissions explicitly approved by the user.
	ApprovedPermissions []string
	// NeedsApproval indicates high-risk permissions or community L3 awaiting approval.
	NeedsApproval bool
	// System marks a builtin that Reims-Go cannot work without: it is always
	// desired and cannot be disabled or removed.
	System bool
}

type serviceRecord struct {
	pluginID string
	version  string
	instance any
}

type pluginEntry struct {
	def             PluginDef
	state           State
	activating      bool
	errMsg          string
	degradedReason  string
	consecutiveErrs int
	scope           *Scope
	updatedAt       time.Time
}

// CommandHandler handles command.invoke requests.
type CommandHandler func(ctx context.Context, args map[string]any) (any, error)

// DiagnosticsCollector gathers diagnostic info for a VM (empty name = host-level).
type DiagnosticsCollector func(ctx context.Context, vmName string) (DiagnosticsEntry, error)

// RegisteredCommand binds a command contribution to its executable handler.
type RegisteredCommand struct {
	Contribution CommandContribution
	Handler      CommandHandler
}

// RegisteredDiagnostics binds a diagnostics contribution to its collector.
type RegisteredDiagnostics struct {
	Contribution DiagnosticsContribution
	Collector    DiagnosticsCollector
}

// RegisteredDownloader binds a downloader contribution to its provider.
type RegisteredDownloader struct {
	Contribution DownloaderContribution
	Provider     downloader.Provider
}

// InProcessEndpoint handles JSON-RPC-style calls and fire-and-forget
// notifications for a compiled-in plugin using the same protocol as an L3
// Sidecar.
type InProcessEndpoint interface {
	Call(ctx context.Context, method string, params any, out any) error
	Notify(method string, params any)
}

// Registry is the unified extension-point and lifecycle kernel for both
// compiled-in builtins and external/bundled plugins.
type Registry struct {
	reconcileMu sync.Mutex // serializes Reconcile passes
	mu          sync.RWMutex

	entries      map[string]*pluginEntry
	services     map[string]serviceRecord // serviceName -> record
	inUseChecker InUseChecker
	busyChecker  InUseChecker
	onChange     []func()
	logger       func(source, line string)
	localeFn     func() i18n.Locale
	ruleSettings func(pluginID, vmName string, maskSecrets bool) map[string]any

	// Extension point tables.
	themes             map[string]ThemeContribution
	activeThemeID      string
	uiScripts          map[string]UIScriptContribution
	locales            map[string][]LocaleContribution
	inputFilters       []InputFilterContribution
	vmTemplates        []VMTemplateContribution
	runtimeSources     []RuntimeSourceContribution
	runtimeKinds       map[string]RuntimeKindContribution
	guestDrivers       map[string]any    // holds driver.Driver without circular imports
	guestDriverOwners  map[string]string // driverID -> registering pluginID
	downloaders        map[string]RegisteredDownloader
	networkProviders   map[string]RegisteredNetworkProvider
	hooks              *HookBus
	commands           map[string]RegisteredCommand
	menus              []MenuContribution
	vmCards            []VMCardContribution
	settingsPages      []SettingsPageContribution
	statusItems        []StatusItemContribution
	panels             []PanelContribution
	views              []ViewContribution
	imageSources       []ImageSourceContribution
	autoInstallers     []AutoInstallerContribution
	diagnostics        []RegisteredDiagnostics
	inProcessEndpoints map[string]InProcessEndpoint
}

// NewRegistry creates an initialized plugin registry.
func NewRegistry(logger func(source, line string)) *Registry {
	r := &Registry{
		entries:            make(map[string]*pluginEntry),
		services:           make(map[string]serviceRecord),
		logger:             logger,
		themes:             make(map[string]ThemeContribution),
		uiScripts:          make(map[string]UIScriptContribution),
		locales:            make(map[string][]LocaleContribution),
		runtimeKinds:       make(map[string]RuntimeKindContribution),
		guestDrivers:       make(map[string]any),
		guestDriverOwners:  make(map[string]string),
		downloaders:        make(map[string]RegisteredDownloader),
		networkProviders:   make(map[string]RegisteredNetworkProvider),
		commands:           make(map[string]RegisteredCommand),
		inProcessEndpoints: make(map[string]InProcessEndpoint),
	}
	r.hooks = NewHookBus(r)
	return r
}

// Hooks returns the registry's hook dispatch bus.
func (r *Registry) Hooks() *HookBus {
	return r.hooks
}

// SetInUseChecker installs the guard that prevents removing plugins whose
// drivers still own VMs. Disabling is guarded by SetBusyChecker instead:
// a disabled plugin keeps its VMs on disk, shown as driver_unavailable.
func (r *Registry) SetInUseChecker(fn InUseChecker) {
	r.mu.Lock()
	r.inUseChecker = fn
	r.mu.Unlock()
}

// SetBusyChecker installs the guard that prevents disabling a plugin while
// work it owns is live (for guest drivers: a VM that is not stopped).
func (r *Registry) SetBusyChecker(fn InUseChecker) {
	r.mu.Lock()
	r.busyChecker = fn
	r.mu.Unlock()
}

// OnChange subscribes to registry state or extension-point changes.
func (r *Registry) OnChange(fn func()) func() {
	if fn == nil {
		return func() {}
	}
	r.mu.Lock()
	r.onChange = append(r.onChange, fn)
	idx := len(r.onChange) - 1
	r.mu.Unlock()
	return func() {
		r.mu.Lock()
		if idx < len(r.onChange) {
			r.onChange[idx] = nil
		}
		r.mu.Unlock()
	}
}

func (r *Registry) notifyChange() {
	r.mu.RLock()
	cbs := append([]func(){}, r.onChange...)
	r.mu.RUnlock()
	for _, cb := range cbs {
		if cb != nil {
			safeInvoke("registry.onChange", cb)
		}
	}
}

func (r *Registry) logf(source, format string, args ...any) {
	if r.logger != nil {
		r.logger(source, fmt.Sprintf(format, args...))
	}
}

// SetLocaleProvider configures how Registry resolves the active host locale.
func (r *Registry) SetLocaleProvider(fn func() i18n.Locale) {
	r.mu.Lock()
	r.localeFn = fn
	r.mu.Unlock()
}

func (r *Registry) currentLocale() i18n.Locale {
	r.mu.RLock()
	fn := r.localeFn
	r.mu.RUnlock()
	if fn != nil {
		return i18n.EffectiveLocale(fn())
	}
	return i18n.Detect()
}

// Register adds or updates a plugin definition. Call Reconcile to apply activation changes.
func (r *Registry) Register(def PluginDef) error {
	if strings.TrimSpace(def.Manifest.ID) == "" {
		return errors.New("plugin manifest missing id")
	}
	if def.Manifest.Version == "" {
		def.Manifest.Version = "0.0.0"
	}
	if def.System {
		def.Desired = true
	}
	var oldScope *Scope
	r.mu.Lock()
	if existing, ok := r.entries[def.Manifest.ID]; ok {
		// If upgrading an already-active plugin, tear down the old scope so
		// Reconcile activates the new definition cleanly.
		if existing.scope != nil && (existing.def.Manifest.Version != def.Manifest.Version || existing.def.InstallDir != def.InstallDir || existing.def.EntryHash != def.EntryHash) {
			oldScope = existing.scope
			existing.scope = nil
			existing.state = StateOff
		}
		existing.def = def
		existing.updatedAt = time.Now()
	} else {
		r.entries[def.Manifest.ID] = &pluginEntry{
			def:       def,
			state:     StateOff,
			updatedAt: time.Now(),
		}
	}
	r.mu.Unlock()
	if oldScope != nil {
		oldScope.Dispose()
	}
	return nil
}

// Unregister disposes and removes a plugin from the registry if not in use.
func (r *Registry) Unregister(ctx context.Context, id string) error {
	if err := r.checkNotInUse(id); err != nil {
		return err
	}
	r.mu.Lock()
	e, ok := r.entries[id]
	if !ok {
		r.mu.Unlock()
		return nil
	}
	e.def.Desired = false
	r.mu.Unlock()

	r.Reconcile(ctx)

	r.mu.Lock()
	delete(r.entries, id)
	r.mu.Unlock()
	r.notifyChange()
	return nil
}

// SetDesired enables or disables a plugin and reconciles dependencies.
func (r *Registry) SetDesired(ctx context.Context, id string, enabled bool) error {
	if !enabled {
		r.mu.RLock()
		e, ok := r.entries[id]
		system := ok && e.def.System
		r.mu.RUnlock()
		if system {
			return fmt.Errorf("plugin %q is part of Reims-Go core and cannot be disabled", id)
		}
		if err := r.checkNotBusy(id); err != nil {
			return err
		}
	}
	r.mu.Lock()
	e, ok := r.entries[id]
	if !ok {
		r.mu.Unlock()
		return fmt.Errorf("plugin %q not found", id)
	}
	if enabled && e.def.NeedsApproval {
		r.mu.Unlock()
		return fmt.Errorf("plugin %q requires permission approval before enabling", id)
	}
	e.def.Desired = enabled
	if enabled {
		// Allow retrying a previously failed plugin on explicit re-enable.
		if e.state == StateFailed {
			e.state = StateOff
		}
		e.errMsg = ""
		e.degradedReason = ""
		e.consecutiveErrs = 0
	}
	r.mu.Unlock()

	r.Reconcile(ctx)
	return nil
}

func (r *Registry) checkNotInUse(id string) error {
	r.mu.RLock()
	checker := r.inUseChecker
	r.mu.RUnlock()
	if checker == nil {
		return nil
	}
	inUse, reason, err := checker(id)
	if err != nil {
		// Fail-closed: query failure is treated as in-use.
		return fmt.Errorf("cannot verify whether plugin %q is in use (treated as in use): %w", id, err)
	}
	if inUse {
		if reason == "" {
			reason = "referenced by existing VMs"
		}
		return fmt.Errorf("plugin %q is in use and cannot be removed: %s", id, reason)
	}
	return nil
}

func (r *Registry) checkNotBusy(id string) error {
	r.mu.RLock()
	checker := r.busyChecker
	r.mu.RUnlock()
	if checker == nil {
		return nil
	}
	busy, reason, err := checker(id)
	if err != nil {
		// Fail-closed like checkNotInUse: an unknown VM state blocks disabling.
		return fmt.Errorf("cannot verify whether plugin %q has running VMs (treated as running): %w", id, err)
	}
	if busy {
		if reason == "" {
			reason = "a VM is running"
		}
		return fmt.Errorf("plugin %q cannot be disabled while its VMs run; stop them first: %s", id, reason)
	}
	return nil
}

// PluginHasPermission reports whether pluginID declares perm.
func (r *Registry) PluginHasPermission(pluginID, perm string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	e, ok := r.entries[pluginID]
	if !ok {
		return false
	}
	for _, p := range e.def.Manifest.Permissions {
		if p == perm {
			return true
		}
	}
	return false
}

// MarkDegraded marks an active plugin as degraded with a reason.
func (r *Registry) MarkDegraded(pluginID, reason string) {
	r.mu.Lock()
	if e, ok := r.entries[pluginID]; ok && (e.state == StateActive || e.state == StateDegraded) {
		e.state = StateDegraded
		e.degradedReason = reason
		e.updatedAt = time.Now()
	}
	r.mu.Unlock()
	r.notifyChange()
}

// MarkFailed marks a plugin as failed and disposes its scope.
func (r *Registry) MarkFailed(pluginID, reason string) {
	r.mu.Lock()
	e, ok := r.entries[pluginID]
	if !ok {
		r.mu.Unlock()
		return
	}
	sc := e.scope
	e.scope = nil
	e.state = StateFailed
	e.errMsg = reason
	e.updatedAt = time.Now()
	r.mu.Unlock()
	if sc != nil {
		sc.Dispose()
	}
	r.notifyChange()
}

// RecordHookOutcome updates consecutive failure tracking and degrades the plugin on threshold.
func (r *Registry) RecordHookOutcome(pluginID string, err error) {
	const degradeThreshold = 3
	r.mu.Lock()
	e, ok := r.entries[pluginID]
	if !ok {
		r.mu.Unlock()
		return
	}
	if err == nil {
		e.consecutiveErrs = 0
		r.mu.Unlock()
		return
	}
	e.consecutiveErrs++
	shouldNotify := false
	if e.consecutiveErrs >= degradeThreshold && e.state == StateActive {
		e.state = StateDegraded
		e.degradedReason = fmt.Sprintf("consecutive hook failures (%d): %v", e.consecutiveErrs, err)
		e.updatedAt = time.Now()
		shouldNotify = true
	}
	r.mu.Unlock()
	if shouldNotify {
		r.logf("plugin", "%s degraded: %s", pluginID, err.Error())
		r.notifyChange()
	}
}

// DisposeAll shuts down every active plugin in reverse dependency order.
func (r *Registry) DisposeAll() {
	r.mu.Lock()
	for _, e := range r.entries {
		e.def.Desired = false
	}
	r.mu.Unlock()
	r.Reconcile(context.Background())
}

// --- Service lookup ---

func (r *Registry) provideService(pluginID, name, version string, svc any) {
	r.mu.Lock()
	r.services[name] = serviceRecord{pluginID: pluginID, version: version, instance: svc}
	r.mu.Unlock()
}

func (r *Registry) unprovideService(pluginID, name string) {
	r.mu.Lock()
	if cur, ok := r.services[name]; ok && cur.pluginID == pluginID {
		delete(r.services, name)
	}
	r.mu.Unlock()
}

// LookupService returns a currently provided service instance.
func (r *Registry) LookupService(name string) (any, bool) {
	r.mu.RLock()
	rec, ok := r.services[name]
	r.mu.RUnlock()
	if !ok {
		return nil, false
	}
	return rec.instance, true
}
