package plugin

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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

// ManagerOptions configures the high-level Plugin Manager.
type ManagerOptions struct {
	Secrets              secretstore.Store
	DataRoot             string
	HostVersion          string
	SafeMode             bool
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

// DesiredFor returns whether pluginID should be enabled according to state.json,
// falling back to defaultEnabled if no saved record exists.
func (m *Manager) DesiredFor(id string, defaultEnabled bool) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.state != nil {
		if rec, ok := m.state.Plugins[id]; ok {
			return rec.Enabled
		}
	}
	return defaultEnabled
}

// LoadBundled registers official L1 plugins embedded inside reims-go.exe (§9).
func (m *Manager) LoadBundled(manifests []Manifest) error {
	for _, man := range manifests {
		if err := ValidateManifest(man, m.opts.HostVersion, true); err != nil {
			return fmt.Errorf("invalid bundled plugin %s: %w", man.ID, err)
		}
		desired := m.DesiredFor(man.ID, man.DefaultEnabled)
		if m.safeMode {
			// Bundled official L1 plugins obey safe mode too if non-builtin?
			// §9: safe mode skips all third-party plugins; bundled official defaults to off anyway.
			if !man.DefaultEnabled {
				desired = false
			}
		}
		if err := m.registry.Register(PluginDef{
			Manifest:  man,
			Source:    SourceBundled,
			Trust:     TrustOfficial,
			Removable: false,
			Desired:   desired,
			LogPath:   m.layout.LogPath(man.ID),
		}); err != nil {
			return err
		}
	}
	return nil
}

// LoadExternal loads all installed packages and dev links from state.json.
// In SafeMode, external plugins are registered as disabled (off) so the user
// can inspect and remove/disable faulty plugins safely (§9).
func (m *Manager) LoadExternal() error {
	m.mu.RLock()
	st := m.state
	safe := m.safeMode
	var devMode bool
	type extEntry struct {
		id  string
		rec PluginRecord
	}
	var entries []extEntry
	if st != nil {
		devMode = st.DeveloperMode
		for id, rec := range st.Plugins {
			if rec == nil || rec.Source == SourceBuiltin || rec.Source == SourceBundled {
				continue
			}
			cp := *rec
			cp.ApprovedPermissions = append([]string(nil), rec.ApprovedPermissions...)
			entries = append(entries, extEntry{id: id, rec: cp})
		}
	}
	m.mu.RUnlock()
	if st == nil {
		return m.stateLoadErr
	}

	if !safe {
		_ = BeginStartupInit(m.layout.Root)
	}

	for _, item := range entries {
		id := item.id
		rec := item.rec
		var dir string
		switch rec.Source {
		case SourceDevLink:
			if !devMode {
				continue
			}
			dir = rec.DevPath
		default:
			if rec.Version == "" || !reReverseDomainID.MatchString(id) {
				continue
			}
			if _, err := ParseSemVer(rec.Version); err != nil {
				continue
			}
			safeDir, err := safeJoin(m.layout.PkgsDir(), id+"/"+rec.Version)
			if err != nil {
				continue
			}
			dir = safeDir
		}
		if dir == "" {
			continue
		}
		if err := m.registerExternalDir(dir, &rec, safe); err != nil && m.opts.Logger != nil {
			m.opts.Logger("plugin", fmt.Sprintf("skipped external plugin %s: %v", id, err))
		}
	}
	// Restore built-in active themes immediately; external themes are restored
	// by SyncActiveTheme once Registry.Reconcile activates their plugins.
	m.SyncActiveTheme()
	return nil
}

func (m *Manager) registerExternalDir(dir string, rec *PluginRecord, safeMode bool) error {
	raw, err := os.ReadFile(filepath.Join(dir, "plugin.json"))
	if err != nil {
		return err
	}
	var man Manifest
	if err := json.Unmarshal(raw, &man); err != nil {
		return err
	}
	if err := ValidateManifest(man, m.opts.HostVersion, false); err != nil {
		return err
	}
	if err := validateDiskContributions(man, dir); err != nil {
		return err
	}
	if rec.ID != "" && man.ID != rec.ID {
		return fmt.Errorf("manifest plugin id %q does not match state record %q", man.ID, rec.ID)
	}
	trust := rec.Trust
	if trust == "" {
		trust = TrustCommunity
	}
	if rec.Source == SourceDevLink {
		trust = TrustDev
	}

	_, entryAbs, entryHash, err := resolveManifestEntry(man, dir, false)
	if err != nil {
		return err
	}

	needsApproval := computeNeedsApproval(man, trust, rec.ApprovedPermissions, rec.ApprovedEntryHash, entryHash)
	// A pre-upgrade install may never have been enabled. Offer one-click
	// enable only if its original official signature can still be verified.
	// Loading it must neither grant permissions nor start it.
	if needsApproval && !rec.Enabled && !safeMode && rec.Source == SourceMarket && trust == TrustOfficial &&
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
		activate = m.buildSidecarActivator(man, entryAbs, rec.BlockingGuardOK)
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
		Activate:            activate,
	})
}

// computeNeedsApproval checks recorded approvals, including those established
// at official market install. A trust label alone never overrides a changed pin.
// Only dev links skip entry hash pinning, since their code changes on every build.
func computeNeedsApproval(m Manifest, trust TrustLevel, approvedPerms []string, approvedHash, currentHash string) bool {
	approvedSet := make(map[string]bool, len(approvedPerms))
	for _, p := range approvedPerms {
		approvedSet[p] = true
	}
	// Any unapproved high-risk permission requires explicit confirmation (§7.1).
	for _, hp := range HighRiskPermissions(m.Permissions) {
		if !approvedSet[hp] {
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
	EndStartupInit(m.layout.Root)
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
	m.registry.DisposeAll()
	m.StopSupervisors()
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
}
