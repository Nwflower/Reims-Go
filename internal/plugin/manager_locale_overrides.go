package plugin

import (
	"maps"
	"slices"
	"strings"

	"github.com/Nwflower/reims-go/internal/i18n"
)

type resolvedManifestOverride struct {
	locale     string
	privileged bool
	ov         PluginManifestOverride
}

func applyLocalizedOverride(lt *LocalizedText, locale, val string, privileged bool) {
	if privileged {
		lt.Set(locale, val)
	} else {
		lt.SetIfEmpty(locale, val)
	}
}

func (m *Manager) activeManifestOverrides() map[string][]resolvedManifestOverride {
	if m == nil || m.safeMode {
		return nil
	}
	contribs := m.registry.Locales()
	if len(contribs) == 0 {
		return nil
	}
	m.mu.RLock()
	dirs := maps.Clone(m.installDirs)
	m.mu.RUnlock()

	var out map[string][]resolvedManifestOverride
	for _, lc := range contribs {
		if len(lc.PluginOverrides) == 0 {
			continue
		}
		canon, ok := i18n.ParseLocale(lc.Locale)
		if !ok {
			continue
		}
		privileged := isPrivilegedLocaleTrustRank(lc.TrustRank)
		if !privileged && (canon == i18n.ZhCN || canon == i18n.EnUS) {
			continue
		}
		packDir := dirs[lc.PluginID]
		for targetID, po := range lc.PluginOverrides {
			var merged PluginManifestOverride
			hasAny := false
			if packDir != "" && strings.TrimSpace(po.ManifestFile) != "" {
				if loaded, err := loadPluginManifestOverrideFile(packDir, po.ManifestFile); err == nil && loaded != nil {
					merged = *loaded
					hasAny = true
				}
			}
			if po.Manifest != nil {
				if po.Manifest.Name != "" {
					merged.Name = po.Manifest.Name
				}
				if po.Manifest.Description != "" {
					merged.Description = po.Manifest.Description
				}
				if len(po.Manifest.Fields) > 0 {
					if merged.Fields == nil {
						merged.Fields = make(map[string]string, len(po.Manifest.Fields))
					}
					for fk, fv := range po.Manifest.Fields {
						merged.Fields[fk] = fv
					}
				}
				hasAny = true
			}
			if !hasAny {
				continue
			}
			if out == nil {
				out = make(map[string][]resolvedManifestOverride)
			}
			out[targetID] = append(out[targetID], resolvedManifestOverride{
				locale:     string(canon),
				privileged: privileged,
				ov:         merged,
			})
		}
	}
	return out
}

func cloneLocalizedText(lt LocalizedText) LocalizedText {
	out := LocalizedText{ZhCN: lt.ZhCN, EnUS: lt.EnUS}
	if len(lt.Extra) > 0 {
		out.Extra = make(map[string]string, len(lt.Extra))
		for k, v := range lt.Extra {
			out.Extra[k] = v
		}
	}
	return out
}

func cloneSettingsSchemaWithOverrides(sc *SettingsSchema, list []resolvedManifestOverride) *SettingsSchema {
	if sc == nil {
		return nil
	}
	cp := *sc
	cp.Title = cloneLocalizedText(sc.Title)
	if len(sc.Properties) > 0 {
		cp.Properties = make(map[string]SettingProperty, len(sc.Properties))
		for pk, prop := range sc.Properties {
			pcp := prop
			pcp.Title = cloneLocalizedText(prop.Title)
			pcp.Description = cloneLocalizedText(prop.Description)
			cp.Properties[pk] = pcp
		}
	}
	for _, r := range list {
		if v := r.ov.Fields["settings.title"]; v != "" {
			applyLocalizedOverride(&cp.Title, r.locale, v, r.privileged)
		}
		for pk, prop := range cp.Properties {
			changed := false
			if v := firstNonEmptyField(r.ov.Fields, "setting."+pk+".title", pk+".title"); v != "" {
				applyLocalizedOverride(&prop.Title, r.locale, v, r.privileged)
				changed = true
			}
			if v := firstNonEmptyField(r.ov.Fields, "setting."+pk+".description", pk+".description"); v != "" {
				applyLocalizedOverride(&prop.Description, r.locale, v, r.privileged)
				changed = true
			}
			if changed {
				cp.Properties[pk] = prop
			}
		}
	}
	return &cp
}

func firstNonEmptyField(fields map[string]string, keys ...string) string {
	if len(fields) == 0 {
		return ""
	}
	for _, k := range keys {
		if v := strings.TrimSpace(fields[k]); v != "" {
			return v
		}
	}
	return ""
}

// LocalizePluginInfos returns a copy of infos enriched with any active Language Pack
// `pluginOverrides` translations for plugin Name, Description, and SettingsSchema.
func (m *Manager) LocalizePluginInfos(infos []PluginInfo) []PluginInfo {
	ovs := m.activeManifestOverrides()
	if len(ovs) == 0 || len(infos) == 0 {
		return infos
	}
	out := make([]PluginInfo, len(infos))
	for i, info := range infos {
		cp := info
		if list := ovs[info.ID]; len(list) > 0 {
			cp.Name = cloneLocalizedText(info.Name)
			cp.Description = cloneLocalizedText(info.Description)
			for _, r := range list {
				if r.ov.Name != "" {
					applyLocalizedOverride(&cp.Name, r.locale, r.ov.Name, r.privileged)
				}
				if r.ov.Description != "" {
					applyLocalizedOverride(&cp.Description, r.locale, r.ov.Description, r.privileged)
				}
			}
			cp.Settings = cloneSettingsSchemaWithOverrides(info.Settings, list)
		}
		out[i] = cp
	}
	return out
}

// overridableText is a contribution text that a Language Pack may replace, and
// the override fields that do so, in order of preference.
type overridableText struct {
	text *LocalizedText
	keys []string
}

// localizeContributions returns a copy of items with the active Language Pack
// overrides applied to the texts that texts lists for each item.
func localizeContributions[T any](m *Manager, items []T, texts func(*T) (pluginID string, list []overridableText)) []T {
	ovs := m.activeManifestOverrides()
	if len(ovs) == 0 || len(items) == 0 {
		return items
	}
	out := slices.Clone(items)
	for i := range out {
		pluginID, list := texts(&out[i])
		for _, t := range list {
			if len(ovs[pluginID]) > 0 {
				*t.text = cloneLocalizedText(*t.text)
			}
			for _, r := range ovs[pluginID] {
				if v := firstNonEmptyField(r.ov.Fields, t.keys...); v != "" {
					applyLocalizedOverride(t.text, r.locale, v, r.privileged)
				}
			}
		}
	}
	return out
}

// LocalizeMenus applies Language Pack overrides to menu titles.
func (m *Manager) LocalizeMenus(items []MenuContribution) []MenuContribution {
	return localizeContributions(m, items, func(c *MenuContribution) (string, []overridableText) {
		return c.PluginID, []overridableText{{&c.Title, []string{"menu." + c.ID + ".title", "command." + c.Command + ".title"}}}
	})
}

// LocalizePanels applies Language Pack overrides to panel titles.
func (m *Manager) LocalizePanels(items []PanelContribution) []PanelContribution {
	return localizeContributions(m, items, func(c *PanelContribution) (string, []overridableText) {
		return c.PluginID, []overridableText{{&c.Title, []string{"panel." + c.ID + ".title"}}}
	})
}

// LocalizeViews applies Language Pack overrides to view titles.
func (m *Manager) LocalizeViews(items []ViewContribution) []ViewContribution {
	return localizeContributions(m, items, func(c *ViewContribution) (string, []overridableText) {
		return c.PluginID, []overridableText{{&c.Title, []string{"view." + c.ID + ".title"}}}
	})
}

// LocalizeImageSources applies Language Pack overrides to image source titles and descriptions.
func (m *Manager) LocalizeImageSources(items []ImageSourceContribution) []ImageSourceContribution {
	return localizeContributions(m, items, func(c *ImageSourceContribution) (string, []overridableText) {
		return c.PluginID, []overridableText{
			{&c.Title, []string{"imageSource." + c.ID + ".title"}},
			{&c.Description, []string{"imageSource." + c.ID + ".description"}},
		}
	})
}

// LocalizeVMCards applies Language Pack overrides to VM card titles and values.
func (m *Manager) LocalizeVMCards(items []VMCardContribution) []VMCardContribution {
	return localizeContributions(m, items, func(c *VMCardContribution) (string, []overridableText) {
		return c.PluginID, []overridableText{
			{&c.Title, []string{"vmCard." + c.ID + ".title"}},
			{&c.Value, []string{"vmCard." + c.ID + ".value"}},
		}
	})
}

// LocalizeSettingsPages applies Language Pack overrides to settings page titles.
func (m *Manager) LocalizeSettingsPages(items []SettingsPageContribution) []SettingsPageContribution {
	return localizeContributions(m, items, func(c *SettingsPageContribution) (string, []overridableText) {
		return c.PluginID, []overridableText{{&c.Title, []string{"settingsPage." + c.ID + ".title"}}}
	})
}

// LocalizeStatusItems applies Language Pack overrides to status item texts and tooltips.
func (m *Manager) LocalizeStatusItems(items []StatusItemContribution) []StatusItemContribution {
	return localizeContributions(m, items, func(c *StatusItemContribution) (string, []overridableText) {
		return c.PluginID, []overridableText{
			{&c.Text, []string{"statusItem." + c.ID + ".text"}},
			{&c.Tooltip, []string{"statusItem." + c.ID + ".tooltip"}},
		}
	})
}
