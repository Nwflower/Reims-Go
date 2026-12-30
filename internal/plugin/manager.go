package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/secretstore"
)

// SidecarDriverFactory builds a guest driver proxy from a Sidecar contribution
// and supervisor without importing internal/driver into internal/plugin.
type SidecarDriverFactory func(contrib GuestDriverContribution, sup *SidecarSupervisor) any

// HostHandlerFactory adds host-owned RPC handlers to each Sidecar.
type HostHandlerFactory func(pluginID string) map[string]RPCRequestHandler

// ErrManagerClosed is returned when a state-persisting operation is attempted
// against a Plugin Manager that has already been closed (e.g. during reload),
// preventing a stale manager from overwriting a newer generation's state.json.
var ErrManagerClosed = errors.New("plugin manager is closed")

type readOnlyQueryKey struct{}

// WithReadOnlyQuery tells guest drivers to inspect without recovering files.
func WithReadOnlyQuery(ctx context.Context) context.Context {
	return context.WithValue(ctx, readOnlyQueryKey{}, true)
}

func IsReadOnlyQuery(ctx context.Context) bool {
	return ctx.Value(readOnlyQueryKey{}) == true
}

// ManagerOptions configures the high-level Plugin Manager.
type ManagerOptions struct {
	Secrets              secretstore.Store
	DataRoot             string
	HostVersion          string
	SafeMode             bool
	ReadOnly             bool
	Keyring              []SigningKey
	RedactFn             func(string) string
	Logger               func(source, line string)
	LocaleFn             func() i18n.Locale
	SidecarDriverFactory SidecarDriverFactory
	HostHandlers         HostHandlerFactory
	OnSettingsChanged    func(pluginID, vmName string)
	// ExternalFilter optionally restricts which external plugins are allowed to
	// activate during LoadExternal/Reconcile without mutating state.json.
	ExternalFilter func(man Manifest) bool
	// OnSidecarStopped runs when a plugin's Sidecar process goes away or its
	// scope is disposed, so the embedder can release what that process left
	// held. It may run more than once for the same plugin and must be
	// idempotent.
	OnSidecarStopped func(pluginID string)
}

// Manager coordinates Registry, StateStore, package installation, safe mode,
// settings, themes, AssetServer, Broker, and L3 Sidecar supervisors.
type Manager struct {
	opts     ManagerOptions
	layout   PluginsLayout
	store    *StateStore
	registry *Registry
	broker   *Broker
	assets   *AssetServer

	mu            sync.RWMutex
	viewStorageMu sync.Mutex
	closed        bool
	state         *StateFile
	stateLoadErr  error
	safeMode      bool
	crashDetected bool
	installDirs   map[string]string // pluginID -> dir (for AssetServer)
	supervisors   map[string]*SidecarSupervisor
	l10nCache     map[string]map[string]string
	l10nGen       uint64
}

// NewManager initializes the Plugin Manager for DataRoot. If state.json is
// corrupt, stateLoadErr is recorded and returned on load rather than wiping state (§6.1).
func NewManager(opts ManagerOptions) (*Manager, error) {
	if opts.Secrets == nil {
		opts.Secrets = secretstore.Native()
	}
	if len(opts.Keyring) == 0 {
		opts.Keyring = DefaultKeyring()
	}
	layout := NewPluginsLayout(opts.DataRoot)
	reg := NewRegistry(opts.Logger)
	if opts.LocaleFn != nil {
		reg.SetLocaleProvider(opts.LocaleFn)
	}
	broker := NewBroker(layout, reg, opts.RedactFn)
	broker.readOnly = opts.ReadOnly

	m := &Manager{
		opts:          opts,
		layout:        layout,
		store:         NewStateStore(layout.Root),
		registry:      reg,
		broker:        broker,
		safeMode:      opts.SafeMode,
		crashDetected: DidLastStartupCrash(layout.Root),
		installDirs:   make(map[string]string),
		supervisors:   make(map[string]*SidecarSupervisor),
		l10nCache:     make(map[string]map[string]string),
	}
	reg.ruleSettings = m.GetSettings
	reg.hookWarning = func(id, event string, err error) {
		_ = broker.notifyChecked(id, "⚠ "+event, err.Error())
	}
	reg.OnChange(func() {
		m.mu.Lock()
		clear(m.l10nCache)
		m.l10nGen++
		m.mu.Unlock()
		m.SyncActiveTheme()
	})
	m.assets = NewAssetServer(func(pluginID string) (string, bool) {
		m.mu.RLock()
		dir, ok := m.installDirs[pluginID]
		m.mu.RUnlock()
		return dir, ok
	})

	st, err := m.store.Load()
	if err != nil {
		m.stateLoadErr = err
		return m, err
	}
	m.state = st
	return m, nil
}

func (m *Manager) Registry() *Registry {
	if m == nil {
		return nil
	}
	return m.registry
}
func (m *Manager) Broker() *Broker {
	if m == nil {
		return nil
	}
	return m.broker
}
func (m *Manager) Assets() *AssetServer  { return m.assets }
func (m *Manager) Layout() PluginsLayout { return m.layout }
func (m *Manager) SafeMode() bool        { return m.safeMode }
func (m *Manager) CrashDetected() bool   { return m.crashDetected }

func (m *Manager) recordLocked(id string) *PluginRecord {
	if m.state == nil {
		return nil
	}
	return m.state.Plugins[id]
}

// DesiredFor falls back to defaultEnabled only for a missing record.
func (m *Manager) DesiredFor(id string, defaultEnabled bool) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if rec := m.recordLocked(id); rec != nil {
		return rec.Enabled
	}
	return defaultEnabled
}

// externalDir is shared by startup and read-only contribution discovery.
func (l PluginsLayout) externalDir(id string, rec *PluginRecord, developerMode bool) string {
	if rec == nil || rec.Source == SourceBuiltin || rec.Source == SourceBundled {
		return ""
	}
	if rec.Source == SourceDevLink {
		if developerMode && strings.TrimSpace(rec.DevPath) != "" {
			return rec.DevPath
		}
		return ""
	}
	if _, err := ParseSemVer(rec.Version); err != nil || !reReverseDomainID.MatchString(id) {
		return ""
	}
	dir, err := safeJoin(l.PkgsDir(), id+"/"+rec.Version)
	if err != nil {
		return ""
	}
	return dir
}

func (rec *PluginRecord) effectiveTrust() TrustLevel {
	if rec.Source == SourceDevLink {
		return TrustDev
	}
	if rec.Trust == "" {
		return TrustCommunity
	}
	return rec.Trust
}

// LoadExternal registers packages and dev links, disabled in safe mode.
func (m *Manager) LoadExternal() error {
	m.mu.RLock()
	if m.state == nil {
		m.mu.RUnlock()
		return m.stateLoadErr
	}
	developerMode := m.state.DeveloperMode
	entries := make(map[string]PluginRecord)
	for id, rec := range m.state.Plugins {
		if rec == nil {
			continue
		}
		cp := *rec
		cp.ApprovedPermissions = slices.Clone(rec.ApprovedPermissions)
		entries[id] = cp
	}
	m.mu.RUnlock()
	if !m.safeMode && !m.opts.ReadOnly {
		_ = BeginStartupInit(m.layout.Root)
	}
	for id, rec := range entries {
		dir := m.layout.externalDir(id, &rec, developerMode)
		if dir == "" {
			continue
		}
		if err := m.registerExternalDir(dir, &rec, m.safeMode); err != nil && m.opts.Logger != nil {
			m.opts.Logger("plugin", fmt.Sprintf("skipped external plugin %s: %v", id, err))
		}
	}
	m.SyncActiveTheme()
	return nil
}

func (m *Manager) registerExternalDir(dir string, rec *PluginRecord, safeMode bool) error {
	pkg, err := m.readExternalPackage(dir)
	if err != nil {
		return err
	}
	return m.registerExternalPackage(pkg, rec, safeMode)
}

// Re-read mutable dev links and persisted installations on load and enable.
// Only fresh archive installs can reuse the staging scan's signature trust.
func (m *Manager) readExternalPackage(dir string) (*VerifiedPackage, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "plugin.json"))
	if err != nil {
		return nil, fmt.Errorf("read plugin.json: %w", err)
	}
	var man Manifest
	if err := json.Unmarshal(raw, &man); err != nil {
		return nil, fmt.Errorf("parse plugin.json: %w", err)
	}
	if err := ValidateManifest(man, m.opts.HostVersion, false); err != nil {
		return nil, err
	}
	if err := validateDiskContributions(man, dir); err != nil {
		return nil, err
	}
	_, entry, hash, err := resolveManifestEntry(man, dir, false, nil)
	if err != nil {
		return nil, err
	}
	return &VerifiedPackage{Manifest: man, InstallDir: dir, EntryPath: entry, EntryHash: hash}, nil
}

func (m *Manager) registerExternalPackage(pkg *VerifiedPackage, rec *PluginRecord, safeMode bool) error {
	man, dir := pkg.Manifest, pkg.InstallDir
	entryAbs, entryHash := pkg.EntryPath, pkg.EntryHash
	if rec.ID != "" && man.ID != rec.ID {
		return fmt.Errorf("manifest plugin id %q does not match state record %q", man.ID, rec.ID)
	}
	trust := rec.effectiveTrust()
	needsApproval := rec.needsApproval(man, trust, entryHash)
	// A pre-upgrade install may never have been enabled. Offer one-click
	// enable only if its original official signature can still be verified.
	// Loading it must neither grant permissions nor start it.
	if needsApproval && !slices.Contains(man.Permissions, PermRawLaunchArgs) && rec.ApprovedRawArgsHash == "" && rec.ApprovedSandbox == "" && !rec.Enabled && !safeMode && rec.Source == SourceMarket && trust == TrustOfficial &&
		rec.ApprovedEntryHash == "" && len(rec.ApprovedPermissions) == 0 && len(rec.InstalledVersions) <= 1 &&
		rec.Version == man.Version && len(m.opts.Keyring) > 0 {
		report := ScanDirectory(dir, m.opts.HostVersion, ScanOptions{Keyring: m.opts.Keyring, RequireChecksums: true})
		needsApproval = report.HardBlocked || report.Trust != TrustOfficial
	}
	desired := rec.Enabled && !safeMode && !needsApproval
	if desired && m.opts.ExternalFilter != nil && !m.opts.ExternalFilter(man) {
		desired = false
	}

	m.mu.Lock()
	m.installDirs[man.ID] = dir
	m.mu.Unlock()

	tier := man.InferTier(false)
	var activate Activator
	if tier == TierL3 && entryAbs != "" {
		activate = m.buildSidecarActivator(man, entryAbs)
	}

	return m.registry.Register(PluginDef{
		Manifest:            man,
		Source:              rec.Source,
		Trust:               trust,
		InstallDir:          dir,
		EntryPath:           entryAbs,
		EntryHash:           entryHash,
		LogPath:             m.layout.LogPath(man.ID),
		Removable:           true,
		Desired:             desired,
		ApprovedPermissions: append([]string(nil), rec.ApprovedPermissions...),
		NeedsApproval:       needsApproval,
		ApprovedRawArgsHash: rec.ApprovedRawArgsHash,
		Activate:            activate,
	})
}

// Pin raw data even for dev links and codeless plugins. A sandbox change also
// changes the authority of an otherwise byte-identical executable.
func (r *PluginRecord) needsApproval(m Manifest, trust TrustLevel, entryHash string) bool {
	return r.ApprovedRawArgsHash != m.rawHash() || r.ApprovedSandbox != m.Sandbox ||
		computeNeedsApproval(m, trust, r.ApprovedPermissions, r.ApprovedEntryHash, entryHash)
}

// A trust label alone never overrides a changed pin. Only dev links skip pinning.
func computeNeedsApproval(m Manifest, trust TrustLevel, approvedPerms []string, approvedHash, currentHash string) bool {
	// Any unapproved high-risk permission requires explicit confirmation (§7.1).
	for _, hp := range HighRiskPermissions(m.Permissions) {
		if !slices.Contains(approvedPerms, hp) {
			return true
		}
	}
	// A changed, removed or unreadable executable/script needs review (§7.2).
	if trust != TrustDev {
		entry, _ := collectApprovalEntryPaths(m)
		return approvedHash != currentHash || (entry != "" && currentHash == "")
	}
	return false
}

// MarkBootComplete clears the plugin startup crash sentinel after Reconcile
// has activated plugins cleanly and ensures any persisted active theme is restored.
func (m *Manager) MarkBootComplete() {
	m.SyncActiveTheme()
	if !m.opts.ReadOnly {
		EndStartupInit(m.layout.Root)
	}
}

func (m *Manager) stateNotLoadedErr() error {
	if m.stateLoadErr != nil {
		return m.stateLoadErr
	}
	return errors.New("plugin state not loaded")
}

// saveStateLocked persists m.state while caller holds m.mu.Lock(). Once
// Close() marks m.closed=true, stale managers refuse to touch plugins/state.json.
func (m *Manager) saveStateLocked() error {
	if m.opts.ReadOnly {
		return errors.New("read-only plugin query")
	}
	if m.closed {
		return ErrManagerClosed
	}
	return m.store.Save(m.state)
}

// StopSupervisors terminates all running Sidecar supervisors without acquiring
// the registry reconcile lock. Used during shutdown to unblock any sidecar RPC
// stuck inside an in-flight Reconcile or startup recovery path.
func (m *Manager) StopSupervisors() {
	if m == nil {
		return
	}
	m.mu.Lock()
	sups := make([]*SidecarSupervisor, 0, len(m.supervisors))
	for id, sup := range m.supervisors {
		sups = append(sups, sup)
		delete(m.supervisors, id)
	}
	m.mu.Unlock()
	for _, sup := range sups {
		sup.Stop()
	}
}

// Close shuts down all active plugins and Sidecar supervisors cleanly and
// fences off any further state.json writes from stale callers. DisposeAll runs
// before marking m.closed=true so plugin teardown callbacks (such as clearing
// temporary auto-install credentials) can still persist their cleanup while
// this manager remains the sole owner of plugins/state.json.
func (m *Manager) Close() {
	if m == nil {
		return
	}
	m.registry.Hooks().Close()
	m.registry.DisposeAll()
	m.StopSupervisors()
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
}
