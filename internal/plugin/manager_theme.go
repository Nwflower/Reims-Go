package plugin

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// ActiveThemePayload is sent to the frontend to apply declarative and interactive themes (§5.1).
type ActiveThemePayload struct {
	ThemeID       string              `json:"theme_id"`
	PluginID      string              `json:"plugin_id,omitempty"`
	ActiveScheme  string              `json:"active_scheme,omitempty"`
	Theme         *ThemeContribution  `json:"theme,omitempty"`
	CustomSchemes []CustomThemeScheme `json:"custom_schemes,omitempty"`
	CSS           string              `json:"css,omitempty"`
	AssetBaseURL  string              `json:"asset_base_url,omitempty"`
	UIScriptURL   string              `json:"ui_script_url,omitempty"`
	UIScriptTrust TrustLevel          `json:"ui_script_trust,omitempty"`
}

// SyncActiveTheme applies the persisted active theme ID in state.json to the
// Registry whenever the theme has been registered and the manager is not in
// safe mode (§5.1). Safe to call repeatedly after startup, upgrade, or re-enable.
func (m *Manager) SyncActiveTheme() {
	if m.safeMode {
		return
	}
	m.mu.RLock()
	activeID := ""
	if m.state != nil {
		activeID = m.state.ActiveThemeID
	}
	m.mu.RUnlock()
	if activeID == "" || activeID == "builtin.theme.default" {
		return
	}
	if cur := m.registry.ActiveTheme(); cur != nil && cur.ID == activeID {
		return
	}
	_ = m.registry.SetActiveTheme(activeID)
}

// --- Theme Management (§5.1) ---

func (m *Manager) SetActiveTheme(themeID, schemeID string) error {
	if m.safeMode && themeID != "" && themeID != "builtin.theme.default" {
		return errors.New("custom themes are disabled in safe mode")
	}
	if err := m.registry.SetActiveTheme(themeID); err != nil {
		return err
	}
	activePluginID := ""
	if th := m.registry.ActiveTheme(); th != nil && th.ID == themeID {
		activePluginID = th.PluginID
	}
	m.mu.Lock()
	if m.state == nil {
		m.mu.Unlock()
		return m.stateNotLoadedErr()
	}
	m.state.ActiveThemeID = themeID
	m.state.ActiveThemePluginID = activePluginID
	m.state.ActiveSchemeID = schemeID
	err := m.saveStateLocked()
	m.mu.Unlock()
	return err
}

func (m *Manager) SaveCustomThemeScheme(scheme CustomThemeScheme) error {
	if strings.TrimSpace(scheme.ID) == "" || strings.TrimSpace(scheme.Name) == "" {
		return errors.New("scheme id and name required")
	}
	for k, v := range scheme.Seeds {
		if err := ValidateCSSTokenValue(v); err != nil {
			return fmt.Errorf("invalid seed %q: %w", k, err)
		}
	}
	m.mu.Lock()
	if m.state == nil {
		m.mu.Unlock()
		return m.stateNotLoadedErr()
	}
	updated := false
	for i := range m.state.CustomSchemes {
		if m.state.CustomSchemes[i].ID == scheme.ID {
			m.state.CustomSchemes[i] = scheme
			updated = true
			break
		}
	}
	if !updated {
		m.state.CustomSchemes = append(m.state.CustomSchemes, scheme)
	}
	err := m.saveStateLocked()
	m.mu.Unlock()
	return err
}

func (m *Manager) DeleteCustomThemeScheme(schemeID string) error {
	m.mu.Lock()
	if m.state == nil {
		m.mu.Unlock()
		return m.stateNotLoadedErr()
	}
	kept := m.state.CustomSchemes[:0]
	for _, s := range m.state.CustomSchemes {
		if s.ID != schemeID {
			kept = append(kept, s)
		}
	}
	m.state.CustomSchemes = kept
	if m.state.ActiveSchemeID == schemeID {
		m.state.ActiveSchemeID = ""
	}
	err := m.saveStateLocked()
	m.mu.Unlock()
	return err
}

// ActiveThemePayload builds the resolved theme bundle for the frontend (§5.1).
// Returns an empty/default payload when using the builtin theme (zero extra CSS).
func (m *Manager) ActiveThemePayload() ActiveThemePayload {
	m.mu.RLock()
	activeScheme := ""
	var customSchemes []CustomThemeScheme
	if m.state != nil {
		activeScheme = m.state.ActiveSchemeID
		customSchemes = append([]CustomThemeScheme(nil), m.state.CustomSchemes...)
	}
	m.mu.RUnlock()

	if m.safeMode {
		return ActiveThemePayload{ThemeID: "builtin.theme.default", CustomSchemes: customSchemes}
	}
	th := m.registry.ActiveTheme()
	if th == nil || th.ID == "builtin.theme.default" {
		return ActiveThemePayload{ThemeID: "builtin.theme.default", CustomSchemes: customSchemes}
	}
	localized := m.LocaleOverrides().LocalizeThemes([]ThemeContribution{*th})
	thCopy := localized[0]

	payload := ActiveThemePayload{
		ThemeID:       thCopy.ID,
		PluginID:      thCopy.PluginID,
		ActiveScheme:  activeScheme,
		Theme:         &thCopy,
		CustomSchemes: customSchemes,
		AssetBaseURL:  "/plugin-assets/" + m.assets.Token() + "/" + thCopy.PluginID + "/",
	}

	m.mu.RLock()
	installDir := m.installDirs[th.PluginID]
	m.mu.RUnlock()

	if installDir != "" && th.Stylesheet != "" {
		if full, err := safeJoin(installDir, th.Stylesheet); err == nil {
			if raw, err := os.ReadFile(full); err == nil {
				if ValidateThemeCSSSafety(string(raw), filepath.Dir(full)) == nil {
					payload.CSS = string(raw)
				}
			}
		}
	}
	if th.UIScript != "" && validateSafeManifestAsset(th.UIScript, "") == nil {
		if info, ok := m.registry.Info(th.PluginID); ok {
			hasPerm := false
			for _, p := range info.Permissions {
				if p.Name == "ui:script" {
					hasPerm = true
					break
				}
			}
			// Only code shipped inside reims-go.exe is pre-approved.
			approved := info.Source == SourceBuiltin || info.Source == SourceBundled
			if !approved && !info.NeedsApproval {
				for _, ap := range info.ApprovedPermissions {
					if ap == "ui:script" {
						approved = true
						break
					}
				}
			}
			// Enforce §5.1 trust boundary: ui:script requires declared and approved permission.
			if hasPerm && approved {
				scriptURL := m.assets.AssetURL(th.PluginID, th.UIScript)
				q := url.Values{}
				if info.Version != "" {
					q.Set("v", info.Version)
				}
				if info.EntryHash != "" {
					h := info.EntryHash
					if len(h) > 12 {
						h = h[:12]
					}
					q.Set("h", h)
				}
				if enc := q.Encode(); enc != "" {
					scriptURL += "?" + enc
				}
				payload.UIScriptURL = scriptURL
				payload.UIScriptTrust = info.Trust
			}
		}
	}
	return payload
}
