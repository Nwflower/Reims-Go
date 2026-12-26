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
	"time"
)

// InstallLocalArchive transactionally installs a local .zip plugin package and
// records it in state.json (disabled by default until user enables/approves it).
func (m *Manager) InstallLocalArchive(ctx context.Context, archivePath string, opts PackageInstallOptions) (*PluginInfo, error) {
	return m.InstallArchiveWithSource(ctx, archivePath, SourceLocal, opts)
}

// InstallArchiveWithSource transactionally installs a .zip plugin package and
// records its origin source (SourceLocal or SourceMarket) in state.json.
func (m *Manager) InstallArchiveWithSource(ctx context.Context, archivePath string, source SourceKind, opts PackageInstallOptions) (*PluginInfo, error) {
	if source == "" {
		source = SourceLocal
	}
	if opts.HostVersion == "" {
		opts.HostVersion = m.opts.HostVersion
	}
	if len(opts.Keyring) == 0 {
		opts.Keyring = m.opts.Keyring
	}
	opts.AllowUnsigned = true

	// InstallArchive normally folds index trust into Trust. Keep the two
	// sources separate until we know which authority verified the package.
	indexTrust := opts.IndexTrust
	opts.IndexTrust = ""
	installed, err := InstallArchive(m.layout, archivePath, opts)
	if err != nil {
		return nil, err
	}
	signatureVerified := installed.Trust == TrustOfficial
	if source == SourceMarket && (indexTrust == TrustOfficial || indexTrust == TrustVerified) &&
		trustSortRank(indexTrust) > trustSortRank(installed.Trust) {
		installed.Trust = indexTrust
	}

	m.mu.Lock()
	if m.state == nil {
		m.mu.Unlock()
		return nil, errors.New("plugin state not loaded")
	}
	rec := m.state.Plugins[installed.Manifest.ID]
	officialMarket := source == SourceMarket && installed.Trust == TrustOfficial
	if rec == nil {
		rec = &PluginRecord{ID: installed.Manifest.ID}
		// Index-only declarative packages may start when the normal gate
		// permits it. Only a verified official signature can seed approvals.
		if officialMarket && !m.safeMode && signatureVerified {
			rec.ApprovedPermissions = append([]string(nil), installed.Manifest.Permissions...)
			rec.ApprovedEntryHash = installed.EntryHash
			rec.AppSettings = map[string]any{signedApprovalKey: true}
			if declaresVMAccess(installed.Manifest.Settings) {
				rec.AppSettings[defaultAIAccessKey] = true
			}
			rec.Enabled = true
		} else if officialMarket && !m.safeMode && len(installed.Manifest.Permissions) == 0 && installed.EntryHash == "" {
			rec.Enabled = true
		}
		m.state.Plugins[installed.Manifest.ID] = rec
	} else if rec.Source == SourceMarket && rec.Trust == TrustOfficial &&
		(!officialMarket || (!signatureVerified && rec.AppSettings[signedApprovalKey] == true)) {
		// Do not transfer automatic approval to a sideload or a less trusted
		// replacement, even with identical entry bytes.
		rec.ApprovedPermissions = nil
		rec.ApprovedEntryHash = ""
		delete(rec.AppSettings, signedApprovalKey)
		rec.Enabled = false
	}
	if !officialMarket || !signatureVerified || !declaresVMAccess(installed.Manifest.Settings) {
		delete(rec.AppSettings, defaultAIAccessKey)
	}
	if !slices.Contains(rec.InstalledVersions, installed.Manifest.Version) {
		rec.InstalledVersions = append(rec.InstalledVersions, installed.Manifest.Version)
	}
	rec.Version = installed.Manifest.Version
	rec.Source = source
	rec.Trust = installed.Trust
	rec.UpdatedAt = time.Now()

	// If upgrade introduces unapproved high-risk permissions or changed binary hash, pause it (§7.1).
	if computeNeedsApproval(installed.Manifest, installed.Trust, rec.ApprovedPermissions, rec.ApprovedEntryHash, installed.EntryHash) {
		rec.Enabled = false
	}
	if err := m.saveStateLocked(); err != nil {
		m.mu.Unlock()
		return nil, err
	}
	recCopy := *rec
	m.mu.Unlock()

	if err := m.registerExternalDir(installed.InstallDir, &recCopy, m.safeMode); err != nil {
		return nil, err
	}
	m.registry.Reconcile(ctx)
	m.SyncActiveTheme()
	info, _ := m.registry.Info(installed.Manifest.ID)
	return &info, nil
}

// LinkDev links a local plugin directory in developer mode (trust=dev, §5.1, §9).
func (m *Manager) LinkDev(ctx context.Context, dir string) (*PluginInfo, error) {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(filepath.Join(absDir, "plugin.json"))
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
	if err := validateDiskContributions(man, absDir); err != nil {
		return nil, err
	}

	m.mu.Lock()
	if m.state == nil {
		m.mu.Unlock()
		return nil, m.stateNotLoadedErr()
	}
	m.state.DeveloperMode = true
	rec := m.state.Plugins[man.ID]
	if rec == nil {
		rec = &PluginRecord{ID: man.ID}
		m.state.Plugins[man.ID] = rec
	}
	rec.Source = SourceDevLink
	delete(rec.AppSettings, defaultAIAccessKey)
	delete(rec.AppSettings, signedApprovalKey)
	rec.Trust = TrustDev
	rec.Version = man.Version
	rec.DevPath = absDir
	rec.Enabled = false
	rec.UpdatedAt = time.Now()
	if err := m.saveStateLocked(); err != nil {
		m.mu.Unlock()
		return nil, err
	}
	recCopy := *rec
	m.mu.Unlock()

	if err := m.registerExternalDir(absDir, &recCopy, m.safeMode); err != nil {
		return nil, err
	}
	m.registry.Reconcile(ctx)
	m.SyncActiveTheme()
	info, _ := m.registry.Info(man.ID)
	return &info, nil
}

// Enable activates a plugin, optionally recording high-risk permission approval (§7.1, §7.2).
func (m *Manager) Enable(ctx context.Context, id string, approveHighRisk bool) error {
	info, ok := m.registry.Info(id)
	if !ok {
		return fmt.Errorf("plugin %q not found", id)
	}
	if m.safeMode && info.Source != SourceBuiltin {
		return errors.New("cannot enable third-party plugins in safe mode")
	}
	if info.NeedsApproval && !approveHighRisk {
		return fmt.Errorf("plugin %q requires explicit high-risk permission approval", id)
	}
	officialMarket := info.Source == SourceMarket && info.Trust == TrustOfficial
	legacyApproval := false
	if officialMarket && !approveHighRisk && len(info.ApprovedPermissions) == 0 {
		// Recheck the legacy signature when the user accepts one-click enable.
		m.mu.RLock()
		rec := m.recordLocked(id)
		unpinned := rec != nil && rec.ApprovedEntryHash == ""
		m.mu.RUnlock()
		man, ok := m.registry.ManifestOf(id)
		if unpinned && ok && computeNeedsApproval(man, info.Trust, nil, "", info.EntryHash) {
			if !m.verifyLegacyOfficial(info.InstallDir, id, info.Version) {
				return fmt.Errorf("plugin %q requires explicit high-risk permission approval", id)
			}
			legacyApproval = true
		}
	}

	m.mu.Lock()
	if m.state == nil {
		m.mu.Unlock()
		return m.stateNotLoadedErr()
	}
	rec := m.state.Plugins[id]
	if rec == nil {
		rec = &PluginRecord{ID: id, Source: info.Source, Trust: info.Trust, Version: info.Version}
		if info.Source == SourceBuiltin && info.Trust == TrustOfficial && declaresVMAccess(info.Settings) {
			rec.AppSettings = map[string]any{defaultAIAccessKey: true}
		}
		m.state.Plugins[id] = rec
	}
	prev := *rec
	rec.Enabled = true
	rec.UpdatedAt = time.Now()
	if approveHighRisk || legacyApproval {
		perms := make([]string, 0, len(info.Permissions))
		for _, p := range info.Permissions {
			perms = append(perms, p.Name)
		}
		rec.ApprovedPermissions = perms
		rec.ApprovedEntryHash = info.EntryHash
	}
	dir := info.InstallDir
	recCopy := *rec
	recCopy.ApprovedPermissions = append([]string(nil), rec.ApprovedPermissions...)
	m.mu.Unlock()

	// Re-read pinned entries in case files changed while disabled.
	var err error
	recheck := approveHighRisk || officialMarket || prev.ApprovedEntryHash != ""
	if recheck && dir != "" && info.Source != SourceBuiltin && info.Source != SourceBundled {
		err = m.registerExternalDir(dir, &recCopy, false)
	}
	if err == nil {
		err = m.registry.SetDesired(ctx, id, true)
	}
	if err != nil {
		m.mu.Lock()
		rec.Enabled, rec.ApprovedPermissions, rec.ApprovedEntryHash = prev.Enabled, prev.ApprovedPermissions, prev.ApprovedEntryHash
		m.mu.Unlock()
		return err
	}
	m.SyncActiveTheme()
	m.mu.Lock()
	if legacyApproval {
		if rec.AppSettings == nil {
			rec.AppSettings = map[string]any{}
		}
		rec.AppSettings[signedApprovalKey] = true
	}
	err = m.saveStateLocked()
	m.mu.Unlock()
	return err
}

// Disable turns off a plugin (if not in use) and persists the state.
func (m *Manager) Disable(ctx context.Context, id string) error {
	m.mu.RLock()
	activeThemeID := ""
	activeThemePluginID := ""
	if m.state != nil {
		activeThemeID = m.state.ActiveThemeID
		activeThemePluginID = m.state.ActiveThemePluginID
	}
	m.mu.RUnlock()
	ownsActiveTheme := activeThemeID != "" && ((activeThemePluginID != "" && activeThemePluginID == id) || m.registry.PluginOwnsTheme(id, activeThemeID))

	if err := m.registry.SetDesired(ctx, id, false); err != nil {
		return err
	}
	m.mu.Lock()
	if m.state == nil {
		m.mu.Unlock()
		return m.stateNotLoadedErr()
	}
	rec := m.state.Plugins[id]
	if rec == nil {
		rec = &PluginRecord{ID: id}
		m.state.Plugins[id] = rec
	}
	rec.Enabled = false
	rec.UpdatedAt = time.Now()
	if ownsActiveTheme && m.state.ActiveThemeID == activeThemeID {
		// If disabling the active theme's plugin, fall back to builtin default theme (§5.1).
		m.state.ActiveThemeID = ""
		m.state.ActiveThemePluginID = ""
		m.state.ActiveSchemeID = ""
	}
	err := m.saveStateLocked()
	m.mu.Unlock()
	return err
}

// Remove uninstalls a removable external plugin (refusing builtins/bundled or in-use plugins).
// Also allows removing orphaned/failed records present only in state.json.
func (m *Manager) Remove(ctx context.Context, id string, purgeData bool) error {
	m.mu.RLock()
	activeThemeID := ""
	activeThemePluginID := ""
	if m.state != nil {
		activeThemeID = m.state.ActiveThemeID
		activeThemePluginID = m.state.ActiveThemePluginID
	}
	m.mu.RUnlock()
	ownsActiveTheme := activeThemeID != "" && ((activeThemePluginID != "" && activeThemePluginID == id) || m.registry.PluginOwnsTheme(id, activeThemeID))

	if info, ok := m.registry.Info(id); ok {
		if !info.Removable {
			return fmt.Errorf("plugin %q is built-in or bundled and cannot be uninstalled (disable it instead)", id)
		}
		if err := m.registry.Unregister(ctx, id); err != nil {
			return err
		}
	} else {
		m.mu.RLock()
		existsInState := m.state != nil && m.state.Plugins[id] != nil
		m.mu.RUnlock()
		if !existsInState {
			return fmt.Errorf("plugin %q not found", id)
		}
		if activeThemeID != "" && activeThemePluginID == "" && m.registry.ThemeOwner(activeThemeID) == "" && (activeThemeID == id || strings.HasPrefix(activeThemeID, id+".")) {
			ownsActiveTheme = true
		}
	}
	m.mu.Lock()
	if m.state == nil {
		m.mu.Unlock()
		return m.stateNotLoadedErr()
	}
	delete(m.state.Plugins, id)
	delete(m.installDirs, id)
	if ownsActiveTheme && m.state.ActiveThemeID == activeThemeID {
		m.state.ActiveThemeID = ""
		m.state.ActiveThemePluginID = ""
		m.state.ActiveSchemeID = ""
	}
	err := m.saveStateLocked()
	m.mu.Unlock()
	if err != nil {
		return err
	}
	_ = os.RemoveAll(filepath.Join(m.layout.PkgsDir(), id))
	if purgeData {
		_ = os.RemoveAll(m.layout.DataDir(id))
		_ = os.Remove(m.layout.LogPath(id))
	}
	return nil
}

// RetireRecords drops state.json records for plugin IDs that no longer exist,
// for example builtins merged into another plugin, and returns the removed
// records so the caller can carry their choices over. Nothing is saved when
// none of the IDs has a record.
func (m *Manager) RetireRecords(ids []string) (map[string]*PluginRecord, error) {
	return m.RetireRecordsInto(ids, "", nil)
}

// RetireRecordsInto drops the state.json records of ids and, in the same save,
// merges the app settings carry derives from them into target's record. One
// write means a crash cannot drop an old record without the setting that
// replaced it. carry may be nil.
func (m *Manager) RetireRecordsInto(ids []string, target string, carry func(removed map[string]*PluginRecord) map[string]any) (map[string]*PluginRecord, error) {
	m.mu.Lock()
	if m.state == nil {
		m.mu.Unlock()
		return nil, m.stateNotLoadedErr()
	}
	removed := map[string]*PluginRecord{}
	for _, id := range ids {
		if rec, ok := m.state.Plugins[id]; ok {
			removed[id] = rec
			delete(m.state.Plugins, id)
		}
	}
	if len(removed) == 0 {
		m.mu.Unlock()
		return removed, nil
	}
	var carried map[string]any
	if carry != nil && target != "" {
		carried = carry(removed)
	}
	if len(carried) > 0 {
		rec := m.state.Plugins[target]
		if rec == nil {
			rec = &PluginRecord{ID: target}
			m.state.Plugins[target] = rec
		}
		if rec.AppSettings == nil {
			rec.AppSettings = map[string]any{}
		}
		for k, v := range carried {
			rec.AppSettings[k] = v
		}
		rec.UpdatedAt = time.Now()
	}
	err := m.saveStateLocked()
	cb := m.opts.OnSettingsChanged
	m.mu.Unlock()
	if err == nil && len(carried) > 0 && cb != nil {
		cb(target, "")
	}
	return removed, err
}
