package plugin

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"time"

	"github.com/Nwflower/reims-go/internal/secretstore"
)

var (
	ErrSecretNotProtected = secretstore.ErrLegacy
	// Only an absent secret permits callers to fall back to another scope.
	ErrSecretEmpty     = errors.New("secret setting is empty")
	errSettingsChanged = errors.New("plugin settings changed during credential access")
)

func scopedSettings(rec *PluginRecord, vm string) map[string]any {
	if rec == nil {
		return nil
	}
	if vm == "" {
		return rec.AppSettings
	}
	return rec.VMSettings[vm]
}

func (m *Manager) settingsSnapshot(pluginID, vm string) (map[string]any, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed {
		return nil, ErrManagerClosed
	}
	if m.state == nil {
		return nil, m.stateNotLoadedErr()
	}
	return maps.Clone(scopedSettings(m.state.Plugins[pluginID], vm)), nil
}

type settingsChange struct {
	pluginID, vm           string
	schema                 *SettingsSchema
	prior, changes, backup map[string]any
}

// Keep the previous settings recoverable without carrying a migrated
// plaintext field into .bak. Preserve unknown properties and large JSON numbers.
func (tx settingsChange) protectBackup(data []byte) ([]byte, error) {
	if len(tx.backup) == 0 {
		return data, nil
	}
	var fields map[string]any
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	if err := d.Decode(&fields); err != nil {
		return nil, err
	}
	root := fields
	path := []string{"plugins", tx.pluginID}
	if tx.vm == "" {
		path = append(path, "app_settings")
	} else {
		path = append(path, "vm_settings", tx.vm)
	}
	for _, name := range path {
		fields, _ = fields[name].(map[string]any)
	}
	for k, v := range tx.backup {
		if fields[k] != tx.prior[k] {
			return nil, errSettingsChanged
		}
		fields[k] = v
	}
	return json.Marshal(root)
}

func (m *Manager) prepareSecret(scope secretstore.Scope, tx *settingsChange, value any) (any, error) {
	text, ok := value.(string)
	if !ok {
		return nil, errors.New("secret must be a string")
	}
	// Clearing or replacing foreign, damaged or inaccessible credentials is
	// unsafe, including automatic cleanup after a failed session.
	if prior := tx.prior[scope.Setting]; prior != nil && prior != "" {
		_, err := m.opts.Secrets.Open(scope, prior)
		if errors.Is(err, ErrSecretNotProtected) {
			old, ok := prior.(string)
			if !ok {
				return nil, secretstore.ErrCorrupt
			}
			backup, err := m.opts.Secrets.Protect(scope, old)
			if err != nil {
				return nil, err
			}
			if tx.backup == nil {
				tx.backup = map[string]any{}
			}
			tx.backup[scope.Setting] = backup
		} else if err != nil {
			return nil, err
		}
	}
	if text == "" {
		return "", nil
	}
	return m.opts.Secrets.Protect(scope, text)
}

// commitSettings rechecks the affected keys after system authorization, then
// publishes the copy only if the state file was saved. No credential call
// runs under the manager lock.
func (m *Manager) commitSettings(tx settingsChange) error {
	pluginID, vm := tx.pluginID, tx.vm
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return ErrManagerClosed
	}
	if m.state == nil {
		return m.stateNotLoadedErr()
	}
	m.registry.mu.RLock()
	entry := m.registry.entries[pluginID]
	var def PluginDef
	if entry != nil {
		def = entry.def
	}
	m.registry.mu.RUnlock()
	if def.Manifest.Settings != tx.schema {
		return errSettingsChanged
	}
	old := m.state.Plugins[pluginID]
	current := scopedSettings(old, vm)
	for k := range tx.changes {
		value, exists := current[k]
		previous, had := tx.prior[k]
		if exists != had || !reflect.DeepEqual(value, previous) {
			return errSettingsChanged
		}
	}
	next := PluginRecord{ID: pluginID}
	if old != nil {
		next = *old
	} else if entry != nil {
		next.Source, next.Trust, next.Enabled = def.Source, def.Trust, def.Desired
	}
	values := make(map[string]any, len(current)+len(tx.changes))
	maps.Copy(values, current)
	maps.Copy(values, tx.changes)
	if vm == "" {
		next.AppSettings = values
	} else {
		next.VMSettings = maps.Clone(next.VMSettings)
		if next.VMSettings == nil {
			next.VMSettings = map[string]map[string]any{}
		}
		next.VMSettings[vm] = values
	}
	next.UpdatedAt = time.Now()
	m.state.Plugins[pluginID] = &next
	if err := m.store.save(m.state, tx.protectBackup); err != nil {
		if old == nil {
			delete(m.state.Plugins, pluginID)
		} else {
			m.state.Plugins[pluginID] = old
		}
		return err
	}
	return nil
}

func (m *Manager) saveSettings(tx settingsChange) error {
	if err := m.commitSettings(tx); err != nil {
		return err
	}
	if cb := m.opts.OnSettingsChanged; cb != nil {
		cb(tx.pluginID, tx.vm)
	}
	return nil
}

// SecretSetting decrypts one secret only for host-owned use.
// The caller must never return the plaintext to a plugin or frontend.
func (m *Manager) SecretSetting(pluginID, vmName, key string) (string, error) {
	info, ok := m.registry.ManifestOf(pluginID)
	if !ok || info.Settings == nil {
		return "", fmt.Errorf("plugin %q has no settings schema", pluginID)
	}
	if !info.Settings.Properties[key].Secret {
		return "", fmt.Errorf("setting %q is not a secret", key)
	}
	prior, err := m.settingsSnapshot(pluginID, vmName)
	if err != nil {
		return "", err
	}
	value, exists := prior[key]
	if !exists || value == "" {
		return "", ErrSecretEmpty
	}
	scope := secretstore.Scope{Plugin: pluginID, VM: vmName, Setting: key}
	plain, err := m.opts.Secrets.Open(scope, value)
	if errors.Is(err, ErrSecretNotProtected) {
		// Upgrade legacy strings only. Compare against the exact pre-authorization
		// snapshot to avoid overwriting a concurrent edit with the stale value.
		text, ok := value.(string)
		if !ok {
			return "", secretstore.ErrCorrupt
		}
		sealed, protectErr := m.opts.Secrets.Protect(scope, text)
		if protectErr != nil {
			return "", protectErr
		}
		fields := map[string]any{key: sealed}
		tx := settingsChange{pluginID: pluginID, vm: vmName, schema: info.Settings, prior: prior, changes: fields, backup: fields}
		if saveErr := m.saveSettings(tx); saveErr != nil {
			return "", saveErr
		}
		return text, nil
	}
	if err != nil {
		return "", err
	}
	current, err := m.settingsSnapshot(pluginID, vmName)
	if err != nil {
		return "", err
	}
	if latest, ok := m.registry.ManifestOf(pluginID); !ok || latest.Settings != info.Settings || !reflect.DeepEqual(current[key], value) {
		return "", errSettingsChanged
	}
	return plain, nil
}
