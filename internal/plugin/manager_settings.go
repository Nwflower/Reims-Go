package plugin

import (
	"cmp"
	"fmt"
	"maps"
	"sort"

	"github.com/Nwflower/reims-go/internal/secretstore"
)

// Host-only approval metadata, never seeded for existing installs.
const (
	defaultAIAccessKey = "$host.default_ai_access"
	signedApprovalKey  = "$host.signed_approval"
)

func declaresVMAccess(schema *SettingsSchema) bool {
	if schema == nil {
		return false
	}
	prop := schema.Properties["allow_ai_access"]
	scope := cmp.Or(prop.Scope, schema.Scope)
	return prop.Type == "boolean" && (scope == "vm" || scope == "both")
}

// DefaultAIAccessEligible still requires the caller to check per-VM consent.
func (m *Manager) DefaultAIAccessEligible(id string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	rec := m.recordLocked(id)
	if m.closed || rec == nil || !rec.Enabled || rec.Trust != TrustOfficial || rec.AppSettings[defaultAIAccessKey] != true {
		return false
	}
	m.registry.mu.RLock()
	defer m.registry.mu.RUnlock()
	entry := m.registry.entries[id]
	return entry != nil && entry.scope != nil && entry.def.Trust == TrustOfficial && entry.def.Source == rec.Source &&
		(rec.Source == SourceBuiltin || (rec.Source == SourceMarket && rec.AppSettings[signedApprovalKey] == true)) && entry.def.Desired &&
		!entry.def.NeedsApproval && declaresVMAccess(entry.def.Manifest.Settings)
}

func inheritsAppSetting(schema *SettingsSchema, key string) bool {
	if schema == nil || key == "allow_ai_access" {
		return false
	}
	prop, exists := schema.Properties[key]
	return exists && cmp.Or(prop.Scope, schema.Scope) == "both"
}

func (m *Manager) GetSettings(pluginID, vmName string, maskSecrets bool) map[string]any {
	info, _ := m.registry.ManifestOf(pluginID)
	schema := info.Settings
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := map[string]any{}
	if schema != nil {
		for k, prop := range schema.Properties {
			if k == "allow_ai_access" && vmName != "" {
				// Only the host can apply a managed VM default.
				out[k] = false
			} else if prop.Default != nil {
				out[k] = prop.Default
			}
		}
	}
	if rec := m.recordLocked(pluginID); rec != nil {
		for k, v := range rec.AppSettings {
			if vmName == "" || inheritsAppSetting(schema, k) {
				out[k] = v
			}
		}
		if vmName != "" {
			maps.Copy(out, rec.VMSettings[vmName])
		}
	}
	delete(out, defaultAIAccessKey)
	delete(out, signedApprovalKey)
	if maskSecrets {
		if schema == nil {
			return map[string]any{}
		}
		for k, v := range out {
			prop, ok := schema.Properties[k]
			if !ok {
				delete(out, k)
				continue
			}
			if (prop.Secret || secretstore.IsEnvelope(v)) && v != "" {
				out[k] = "••••••••"
			}
		}
	}
	return out
}

// DownloaderSettings returns a plugin's app settings to its own downloader
// sidecar, decrypting x-secret values only for that download request.
func (m *Manager) DownloaderSettings(pluginID string) (map[string]any, error) {
	info, ok := m.registry.Info(pluginID)
	if !ok {
		return nil, fmt.Errorf("plugin %q is unavailable", pluginID)
	}
	settings := m.GetSettings(pluginID, "", true)
	for key, value := range settings {
		if info.Settings == nil || !info.Settings.Properties[key].Secret || value == "" {
			continue
		}
		if !m.SettingConfigured(pluginID, "", key) {
			delete(settings, key)
			continue
		}
		plain, err := m.SecretSetting(pluginID, "", key)
		if err != nil {
			return nil, fmt.Errorf("decrypt downloader setting %q: %w", key, err)
		}
		settings[key] = plain
	}
	return settings, nil
}

// SettingConfigured reports whether a value was explicitly saved at the requested scope.
func (m *Manager) SettingConfigured(pluginID, vmName, key string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	rec := m.recordLocked(pluginID)
	if _, ok := scopedSettings(rec, vmName)[key]; ok || rec == nil || vmName == "" {
		return ok
	}
	info, _ := m.registry.ManifestOf(pluginID)
	_, ok := rec.AppSettings[key]
	return ok && inheritsAppSetting(info.Settings, key)
}

// SavedBoolSettingState reads an explicitly stored boolean setting without
// applying schema defaults, and reports whether a value was explicitly saved.
func (m *Manager) SavedBoolSettingState(pluginID, vmName, key string) (bool, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	enabled, ok := scopedSettings(m.recordLocked(pluginID), vmName)[key].(bool)
	return enabled, ok
}

// SavedBoolSetting reports explicit opt-in only, ignoring defaults.
func (m *Manager) SavedBoolSetting(pluginID, vmName, key string) bool {
	enabled, _ := m.SavedBoolSettingState(pluginID, vmName, key)
	return enabled
}

func (m *Manager) SetSettings(pluginID, vmName string, values map[string]any) error {
	return m.setSettings(pluginID, vmName, values, internalSettings)
}

type settingPolicy int

const (
	internalSettings settingPolicy = iota
	declaredSettings
	secretOnly
)

// SetDeclaredSettings fences user input against stale or missing plugin schemas.
func (m *Manager) SetDeclaredSettings(pluginID, vmName string, values map[string]any) error {
	return m.setSettings(pluginID, vmName, values, declaredSettings)
}

// SetSecretSetting prevents a session from passing a password through a
// setting that lost its secret declaration during a plugin reload.
func (m *Manager) SetSecretSetting(pluginID, vmName, key, value string) error {
	err := m.setSettings(pluginID, vmName, map[string]any{key: value}, secretOnly)
	if err != nil && value == "" && m.opts.Logger != nil {
		m.opts.Logger("plugin", "Could not clear a protected setting. Check credential access and data folder permissions.")
	}
	return err
}

func (m *Manager) setSettings(pluginID, vmName string, values map[string]any, policy settingPolicy) error {
	info, _ := m.registry.ManifestOf(pluginID)
	prior, err := m.settingsSnapshot(pluginID, vmName)
	if err != nil {
		return err
	}
	tx := settingsChange{pluginID: pluginID, vm: vmName, schema: info.Settings, prior: prior, changes: make(map[string]any, len(values))}
	for key, value := range values {
		if key == defaultAIAccessKey || key == signedApprovalKey {
			return fmt.Errorf("reserved host setting %q", key)
		}
		if policy != internalSettings {
			if info.Settings == nil {
				return fmt.Errorf("plugin %q has no settings schema", pluginID)
			}
			if _, ok := info.Settings.Properties[key]; !ok {
				return fmt.Errorf("unknown setting %q", key)
			}
		}
		if info.Settings == nil || !info.Settings.Properties[key].Secret {
			if policy == secretOnly || secretstore.IsEnvelope(prior[key]) {
				return fmt.Errorf("setting %q requires a secret schema", key)
			}
			tx.changes[key] = value
			continue
		}
		if policy != secretOnly && value == "••••••••" {
			continue
		}
		if old, exists := prior[key]; exists && old == nil {
			return secretstore.ErrCorrupt
		}
		scope := secretstore.Scope{Plugin: pluginID, VM: vmName, Setting: key}
		protected, err := m.prepareSecret(scope, &tx, value)
		if err != nil {
			return fmt.Errorf("protect secret setting %q: %w", key, err)
		}
		tx.changes[key] = protected
	}
	if len(tx.changes) == 0 {
		return nil
	}
	return m.saveSettings(tx)
}

// SavedVMSettingsForPlugin returns a copy of all saved per-VM setting maps for pluginID.
func (m *Manager) SavedVMSettingsForPlugin(pluginID string) map[string]map[string]any {
	m.mu.RLock()
	defer m.mu.RUnlock()
	rec := m.recordLocked(pluginID)
	if rec == nil || len(rec.VMSettings) == 0 {
		return nil
	}
	out := make(map[string]map[string]any, len(rec.VMSettings))
	for vmName, kv := range rec.VMSettings {
		out[vmName] = maps.Clone(kv)
	}
	return out
}

// GetAllVMSettings returns pluginID -> settings map for vmName across active plugins.
func (m *Manager) GetAllVMSettings(vmName string) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, info := range m.registry.List() {
		if info.Settings == nil || (info.State != StateActive && info.State != StateDegraded) {
			continue
		}
		hasVMProp := info.Settings.Scope == "vm" || info.Settings.Scope == "both"
		if !hasVMProp {
			for _, p := range info.Settings.Properties {
				if p.Scope == "vm" || p.Scope == "both" {
					hasVMProp = true
					break
				}
			}
		}
		if hasVMProp {
			out[info.ID] = m.GetSettings(info.ID, vmName, true)
		}
	}
	return out
}

// ActiveVMNamesWithSetting scans saved VM settings for pluginID where key==true.
func (m *Manager) ActiveVMNamesWithSetting(pluginID, key string) []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	rec := m.recordLocked(pluginID)
	if rec == nil || len(rec.VMSettings) == 0 {
		return nil
	}
	var out []string
	for vmName, kv := range rec.VMSettings {
		if b, ok := kv[key].(bool); ok && b {
			out = append(out, vmName)
		}
	}
	sort.Strings(out)
	return out
}
