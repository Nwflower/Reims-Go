package plugin

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// --- Settings store (app-scoped & vm-scoped, hiding x-secret on readback) ---

func inheritsAppSetting(schema *SettingsSchema, key string) bool {
	if schema == nil {
		return false
	}
	prop, exists := schema.Properties[key]
	if !exists {
		return false
	}
	if prop.Scope != "" {
		return prop.Scope == "both"
	}
	return schema.Scope == "both"
}

func (m *Manager) GetSettings(pluginID, vmName string, maskSecrets bool) map[string]any {
	var schema *SettingsSchema
	if info, ok := m.registry.Info(pluginID); ok {
		schema = info.Settings
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := map[string]any{}
	// Seed defaults from schema.
	if schema != nil {
		for k, prop := range schema.Properties {
			if prop.Default != nil {
				out[k] = prop.Default
			}
		}
	}
	if m.state != nil {
		if rec := m.state.Plugins[pluginID]; rec != nil {
			for k, v := range rec.AppSettings {
				if vmName == "" || inheritsAppSetting(schema, k) {
					out[k] = v
				}
			}
			if vmName != "" {
				for k, v := range rec.VMSettings[vmName] {
					out[k] = v
				}
			}
		}
	}
	if maskSecrets && schema != nil {
		for k, prop := range schema.Properties {
			if prop.Secret {
				if _, exists := out[k]; exists && out[k] != "" {
					out[k] = "••••••••"
				}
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
	settings := m.GetSettings(pluginID, "", false)
	if info.Settings == nil {
		return settings, nil
	}
	for key, property := range info.Settings.Properties {
		if !property.Secret {
			continue
		}
		text, ok := settings[key].(string)
		if !ok || !strings.HasPrefix(text, protectedSecretPrefix) {
			continue
		}
		plain, err := unprotectSettingSecret(text)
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
	if m.state == nil {
		return false
	}
	rec := m.state.Plugins[pluginID]
	if rec == nil {
		return false
	}
	if vmName != "" {
		if _, ok := rec.VMSettings[vmName][key]; ok {
			return true
		}
		var schema *SettingsSchema
		if info, ok := m.registry.Info(pluginID); ok {
			schema = info.Settings
		}
		if !inheritsAppSetting(schema, key) {
			return false
		}
	}
	_, ok := rec.AppSettings[key]
	return ok
}

// SavedBoolSetting reads an explicitly stored boolean without applying schema
// defaults. Security decisions must not be authorized by plugin metadata.
func (m *Manager) SavedBoolSetting(pluginID, vmName, key string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.state == nil {
		return false
	}
	record := m.state.Plugins[pluginID]
	if record == nil {
		return false
	}
	values := record.AppSettings
	if vmName != "" {
		values = record.VMSettings[vmName]
	}
	enabled, _ := values[key].(bool)
	return enabled
}

func (m *Manager) SetSettings(pluginID, vmName string, values map[string]any) error {
	info, hasInfo := m.registry.Info(pluginID)
	prepared := make(map[string]any, len(values))
	for key, value := range values {
		if hasInfo && info.Settings != nil {
			if property, ok := info.Settings.Properties[key]; ok && property.Secret {
				if value == "••••••••" {
					continue
				}
				text, ok := value.(string)
				if !ok {
					return fmt.Errorf("secret setting %q must be a string", key)
				}
				if text == "" {
					prepared[key] = ""
					continue
				}
				protected, err := protectSettingSecret(text)
				if err != nil {
					return fmt.Errorf("protect secret setting %q: %w", key, err)
				}
				prepared[key] = protected
				continue
			}
		}
		prepared[key] = value
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return ErrManagerClosed
	}
	if m.state == nil {
		m.mu.Unlock()
		return m.stateNotLoadedErr()
	}
	rec := m.state.Plugins[pluginID]
	if rec == nil {
		rec = &PluginRecord{ID: pluginID}
		if hasInfo {
			rec.Source = info.Source
			rec.Trust = info.Trust
			rec.Enabled = info.Enabled
		}
		m.state.Plugins[pluginID] = rec
	}
	if vmName == "" {
		if rec.AppSettings == nil {
			rec.AppSettings = map[string]any{}
		}
		for k, v := range prepared {
			rec.AppSettings[k] = v
		}
	} else {
		if rec.VMSettings == nil {
			rec.VMSettings = map[string]map[string]any{}
		}
		if rec.VMSettings[vmName] == nil {
			rec.VMSettings[vmName] = map[string]any{}
		}
		for k, v := range prepared {
			rec.VMSettings[vmName][k] = v
		}
	}
	rec.UpdatedAt = time.Now()
	err := m.saveStateLocked()
	cb := m.opts.OnSettingsChanged
	m.mu.Unlock()
	if err == nil && cb != nil {
		cb(pluginID, vmName)
	}
	return err
}

// SecretSetting decrypts a DPAPI-protected setting only for host-owned use.
// The caller must never return the plaintext to a plugin or frontend.
func (m *Manager) SecretSetting(pluginID, vmName, key string) (string, error) {
	info, ok := m.registry.Info(pluginID)
	if !ok || info.Settings == nil {
		return "", fmt.Errorf("plugin %q has no settings schema", pluginID)
	}
	property, ok := info.Settings.Properties[key]
	if !ok || !property.Secret {
		return "", fmt.Errorf("setting %q is not a secret", key)
	}
	m.mu.RLock()
	if m.state == nil {
		m.mu.RUnlock()
		return "", m.stateNotLoadedErr()
	}
	values := map[string]any(nil)
	if record := m.state.Plugins[pluginID]; record != nil {
		if vmName == "" {
			values = record.AppSettings
		} else {
			values = record.VMSettings[vmName]
		}
	}
	text, _ := values[key].(string)
	m.mu.RUnlock()
	if text == "" {
		return "", ErrSecretEmpty
	}
	if strings.HasPrefix(text, protectedSecretPrefix) {
		return unprotectSettingSecret(text)
	}
	// Versions before DPAPI protection stored secret settings as plain text.
	// Re-save the legacy value through SetSettings so the next read is protected.
	if err := m.SetSettings(pluginID, vmName, map[string]any{key: text}); err != nil {
		return "", fmt.Errorf("migrate legacy secret setting %q: %w", key, err)
	}
	return text, nil
}

// SavedVMSettingsForPlugin returns a copy of all saved per-VM setting maps for pluginID.
func (m *Manager) SavedVMSettingsForPlugin(pluginID string) map[string]map[string]any {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.state == nil {
		return nil
	}
	rec := m.state.Plugins[pluginID]
	if rec == nil || len(rec.VMSettings) == 0 {
		return nil
	}
	out := make(map[string]map[string]any, len(rec.VMSettings))
	for vmName, kv := range rec.VMSettings {
		cp := make(map[string]any, len(kv))
		for k, v := range kv {
			cp[k] = v
		}
		out[vmName] = cp
	}
	return out
}

// GetAllVMSettings returns pluginID -> settings map for vmName across active plugins.
func (m *Manager) GetAllVMSettings(vmName string) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, info := range m.registry.List() {
		if info.State != StateActive && info.State != StateDegraded {
			continue
		}
		if info.Settings == nil {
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
	if m.state == nil {
		return nil
	}
	rec := m.state.Plugins[pluginID]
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
