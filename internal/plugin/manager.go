package plugin

import (
	"cmp"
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

// SidecarDriverFactory builds guest driver proxies without importing internal/driver.
type SidecarDriverFactory func(contrib GuestDriverContribution, sup *SidecarSupervisor) any

// HostHandlerFactory adds host-owned RPC handlers to each Sidecar.
type HostHandlerFactory func(pluginID string) map[string]RPCRequestHandler

// ErrManagerClosed prevents stale managers from overwriting a newer state.json.
var ErrManagerClosed = errors.New("plugin manager is closed")

type readOnlyQueryKey struct{}

// WithReadOnlyQuery tells guest drivers to inspect without recovering files.
func WithReadOnlyQuery(ctx context.Context) context.Context {
	return context.WithValue(ctx, readOnlyQueryKey{}, true)
}

func IsReadOnlyQuery(ctx context.Context) bool { return ctx.Value(readOnlyQueryKey{}) == true }

type ManagerOptions struct {
	Secrets              secretstore.Store
	DataRoot             string
	HostVersion          string
	SafeMode, ReadOnly   bool
	Keyring              []SigningKey
	RedactFn             func(string) string
	Logger               func(source, line string)
	LocaleFn             func() i18n.Locale
	SidecarDriverFactory SidecarDriverFactory
	HostHandlers         HostHandlerFactory
	OnSettingsChanged    func(pluginID, vmName string)
	// ExternalFilter restricts activation without changing state.json.
	ExternalFilter func(man Manifest) bool
	// OnSidecarStopped must idempotently release resources on exit or scope disposal.
	OnSidecarStopped func(pluginID string)
}

// Manager coordinates plugin state, registration and sidecar lifetimes.
type Manager struct {
	opts     ManagerOptions
	layout   PluginsLayout
	store    *StateStore
	registry *Registry
	broker   *Broker
	assets   *AssetServer

	mu                 sync.RWMutex
	viewStorageMu      sync.Mutex
	closed             bool
	state              *StateFile
	stateLoadErr       error
	safeMode           bool
	bootFile           *os.File
	installDirs        map[string]string // pluginID -> dir (for AssetServer)
	supervisors        map[string]*SidecarSupervisor
	l10nCache          map[string]map[string]string
	l10nGen            uint64
	observedCrashPaths map[string][]byte
}

// NewManager retains and reports state.json load errors to prevent data loss.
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
		opts: opts, layout: layout, store: NewStateStore(layout.Root),
		registry: reg, broker: broker, safeMode: opts.SafeMode,
		observedCrashPaths: scanCrashSentinels(layout.Root, !opts.ReadOnly),
		installDirs:        make(map[string]string),
		supervisors:        make(map[string]*SidecarSupervisor),
		l10nCache:          make(map[string]map[string]string),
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

	m.state, m.stateLoadErr = m.store.Load()
	return m, m.stateLoadErr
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
func (m *Manager) CrashDetected() bool   { return len(m.observedCrashPaths) != 0 }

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
	return cmp.Or(rec.Trust, TrustCommunity)
}

// LoadExternal registers packages and dev links, disabled in safe mode.
func (m *Manager) LoadExternal() error {
	m.mu.Lock()
	if m.state == nil {
		m.mu.Unlock()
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
	m.beginBoot()
	m.mu.Unlock()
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

// Only fresh installs may reuse the staging scan. Recheck mutable packages on load and enable.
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
	// Offer one-click enable only after rechecking the original official signature.
	// Loading an unapproved install must neither grant permissions nor start it.
	if needsApproval && !slices.Contains(man.Permissions, PermRawLaunchArgs) && rec.ApprovedRawArgsHash == "" && rec.ApprovedSandbox == "" && !rec.Enabled && !safeMode && rec.Source == SourceMarket && trust == TrustOfficial &&
		rec.ApprovedEntryHash == "" && len(rec.ApprovedPermissions) == 0 && len(rec.InstalledVersions) <= 1 &&
		rec.Version == man.Version && len(m.opts.Keyring) > 0 {
		report := ScanDirectory(dir, m.opts.HostVersion, ScanOptions{Keyring: m.opts.Keyring, RequireChecksums: true})
		needsApproval = report.HardBlocked || report.Trust != TrustOfficial
	}
	desired := rec.Enabled && !safeMode && !needsApproval &&
		(m.opts.ExternalFilter == nil || m.opts.ExternalFilter(man))

	m.mu.Lock()
	m.installDirs[man.ID] = dir
	m.mu.Unlock()

	var activate Activator
	if man.InferTier(false) == TierL3 && entryAbs != "" {
		activate = m.buildSidecarActivator(man, entryAbs)
	}

	return m.registry.Register(PluginDef{
		Manifest: man, Source: rec.Source, Trust: trust,
		InstallDir: dir, EntryPath: entryAbs, EntryHash: entryHash,
		LogPath: m.layout.LogPath(man.ID), Removable: true, Desired: desired,
		ApprovedPermissions: append([]string(nil), rec.ApprovedPermissions...),
		NeedsApproval:       needsApproval,
		ApprovedRawArgsHash: rec.ApprovedRawArgsHash,
		Activate:            activate,
	})
}

// Pin raw data and sandbox authority even for dev links and codeless plugins.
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

// MarkBootComplete restores the active theme and clears the sentinel after Reconcile.
func (m *Manager) MarkBootComplete() {
	m.SyncActiveTheme()
	m.CancelBoot()
	if m.opts.ReadOnly {
		return
	}
	for path, snapshot := range m.observedCrashPaths {
		if legacyMarker(filepath.Base(path)) {
			if raw, err := os.ReadFile(path); err != nil || snapshot == nil || !slices.Equal(snapshot, raw) {
				continue
			}
		} else if m.safeMode || !inspectBootMarker(path, false) {
			continue
		}
		_ = os.Remove(path)
	}
}

// CancelBoot may retire only our own marker and never a prior crash.
func (m *Manager) CancelBoot() {
	m.mu.Lock()
	m.releaseOwnBootMarker(true)
	m.mu.Unlock()
}

func (m *Manager) stateNotLoadedErr() error {
	if m.stateLoadErr != nil {
		return m.stateLoadErr
	}
	return errors.New("plugin state not loaded")
}

// saveStateLocked rejects stale writers under m.mu after Close.
func (m *Manager) saveStateLocked() error {
	if m.opts.ReadOnly {
		return errors.New("read-only plugin query")
	}
	if m.closed {
		return ErrManagerClosed
	}
	return m.store.Save(m.state)
}

// StopSupervisors unblocks stuck sidecar RPCs without taking the reconcile lock.
func (m *Manager) StopSupervisors() {
	if m == nil {
		return
	}
	m.mu.Lock()
	sups := m.supervisors
	m.supervisors = make(map[string]*SidecarSupervisor)
	m.mu.Unlock()
	for _, sup := range sups {
		sup.Stop()
	}
}

// Close lets teardown callbacks persist cleanup before fencing state.json writes.
func (m *Manager) Close() {
	if m == nil {
		return
	}
	m.registry.Hooks().Close()
	m.registry.DisposeAll()
	m.StopSupervisors()
	m.mu.Lock()
	m.closed = true
	m.releaseOwnBootMarker(false)
	m.mu.Unlock()
}
