package plugin

import (
	"maps"
	"slices"
	"strings"

	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/plugin/internal/localeov"
)

// LocaleOverrides holds the resolved language pack overrides for one list request.
type LocaleOverrides struct {
	registry *Registry
	entries  map[string][]localeov.Entry
}

// LocaleOverrides resolves manifest files once for all fields in this request.
func (m *Manager) LocaleOverrides() LocaleOverrides {
	return LocaleOverrides{registry: m.Registry(), entries: m.activeManifestOverrides()}
}

// Registry supplies owner lookups from the same plugin generation.
func (o LocaleOverrides) Registry() *Registry { return o.registry }

func (m *Manager) activeManifestOverrides() map[string][]localeov.Entry {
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

	var out map[string][]localeov.Entry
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
					maps.Copy(merged.Fields, po.Manifest.Fields)
				}
				hasAny = true
			}
			if !hasAny {
				continue
			}
			if out == nil {
				out = make(map[string][]localeov.Entry)
			}
			out[targetID] = append(out[targetID], localeov.Entry{
				Locale:      string(canon),
				Privileged:  privileged,
				Name:        merged.Name,
				Description: merged.Description,
				Fields:      merged.Fields,
			})
		}
	}
	return out
}

func cloneSettingsSchemaWithOverrides(sc *SettingsSchema, list []localeov.Entry, prefixes ...string) *SettingsSchema {
	if sc == nil {
		return nil
	}
	cp := *sc
	localeov.ApplyFields(list, []localeov.FieldTarget{
		{Text: &cp.Title, Keys: localeov.SchemaTitleKeys(prefixes)},
	})
	if len(sc.Properties) == 0 {
		return &cp
	}
	cp.Properties = make(map[string]SettingProperty, len(sc.Properties))
	for pk, prop := range sc.Properties {
		localeov.ApplyFields(list, []localeov.FieldTarget{
			{Text: &prop.Title, Keys: localeov.SchemaFieldKeys(pk, "title", prefixes)},
			{Text: &prop.Description, Keys: localeov.SchemaFieldKeys(pk, "description", prefixes), Optional: true},
		})
		prop.EnumLabels = localeov.ApplyEnumLabels(prop.EnumLabels, prop.Enum, pk, list, prefixes)
		cp.Properties[pk] = prop
	}
	return &cp
}

// LocalizeSettingsSchema returns a copy of sc enriched with active Language Pack
// `pluginOverrides[targetID]` translations. Optional prefixes (e.g. "create")
// are checked ahead of the default "setting" and bare property keys.
func (o LocaleOverrides) LocalizeSettingsSchema(targetID string, sc *SettingsSchema, prefixes ...string) *SettingsSchema {
	if sc == nil || targetID == "" {
		return sc
	}
	list := o.entries[targetID]
	if len(list) == 0 {
		return sc
	}
	return cloneSettingsSchemaWithOverrides(sc, list, prefixes...)
}

// LocalizePluginName returns a copy of name enriched with active Language Pack
// `pluginOverrides[targetID]` translations. Any fieldKeys are checked ahead of
// `manifest.name` within each override.
func (o LocaleOverrides) LocalizePluginName(targetID string, name LocalizedText, fieldKeys ...string) LocalizedText {
	if targetID == "" {
		return name
	}
	return localeov.ApplyText(name, o.entries[targetID], true, fieldKeys...)
}

// LocalizePluginField returns a copy of lt enriched with the first non-empty
// field among keys in active Language Pack `pluginOverrides[targetID].manifest.fields`.
func (o LocaleOverrides) LocalizePluginField(targetID string, lt LocalizedText, keys ...string) LocalizedText {
	if targetID == "" || len(keys) == 0 {
		return lt
	}
	return localeov.ApplyText(lt, o.entries[targetID], false, keys...)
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
			localeov.ApplyNameDescription(&cp.Name, &cp.Description, list)
			cp.Settings = cloneSettingsSchemaWithOverrides(info.Settings, list)
		}
		out[i] = cp
	}
	return out
}

// LocalizeMenus applies Language Pack overrides to menu titles.
func (o LocaleOverrides) LocalizeMenus(items []MenuContribution) []MenuContribution {
	return localeov.LocalizeItems(items, o.entries, func(c *MenuContribution) (string, []localeov.FieldTarget) {
		return c.PluginID, []localeov.FieldTarget{{Text: &c.Title, Keys: []string{"menu." + c.ID + ".title", "command." + c.Command + ".title"}}}
	})
}

// LocalizePanels applies Language Pack overrides to panel titles.
func (o LocaleOverrides) LocalizePanels(items []PanelContribution) []PanelContribution {
	return localeov.LocalizeItems(items, o.entries, func(c *PanelContribution) (string, []localeov.FieldTarget) {
		return c.PluginID, []localeov.FieldTarget{{Text: &c.Title, Keys: []string{"panel." + c.ID + ".title"}}}
	})
}

// LocalizeViews applies Language Pack overrides to view titles.
func (o LocaleOverrides) LocalizeViews(items []ViewContribution) []ViewContribution {
	return localeov.LocalizeItems(items, o.entries, func(c *ViewContribution) (string, []localeov.FieldTarget) {
		return c.PluginID, []localeov.FieldTarget{{Text: &c.Title, Keys: []string{"view." + c.ID + ".title"}}}
	})
}

// LocalizeImageSources applies Language Pack overrides to image source titles and descriptions.
func (o LocaleOverrides) LocalizeImageSources(items []ImageSourceContribution) []ImageSourceContribution {
	return localeov.LocalizeItems(items, o.entries, func(c *ImageSourceContribution) (string, []localeov.FieldTarget) {
		return c.PluginID, []localeov.FieldTarget{
			{Text: &c.Title, Keys: []string{"imageSource." + c.ID + ".title"}},
			{Text: &c.Description, Keys: []string{"imageSource." + c.ID + ".description"}, Optional: true},
		}
	})
}

// LocalizeThemes applies Language Pack overrides to theme names, descriptions, and preset scheme names.
func (o LocaleOverrides) LocalizeThemes(items []ThemeContribution) []ThemeContribution {
	ovs := o.entries
	if len(ovs) == 0 || len(items) == 0 {
		return items
	}
	out := slices.Clone(items)
	for i := range out {
		th := &out[i]
		pid := th.PluginID
		if pid == "" && o.registry != nil {
			pid = o.registry.ThemeOwner(th.ID)
		}
		list := ovs[pid]
		if len(list) == 0 {
			continue
		}
		targets := make([]localeov.FieldTarget, 2, 2+len(th.Schemes))
		targets[0] = localeov.FieldTarget{Text: &th.Name, Keys: []string{"theme." + th.ID + ".name", "theme.name"}}
		targets[1] = localeov.FieldTarget{Text: &th.Description, Keys: []string{"theme." + th.ID + ".description", "theme.description"}, Optional: true}
		if len(th.Schemes) > 0 {
			th.Schemes = slices.Clone(th.Schemes)
			for j := range th.Schemes {
				sid := th.Schemes[j].ID
				targets = append(targets, localeov.FieldTarget{
					Text: &th.Schemes[j].Name,
					Keys: []string{"theme." + th.ID + ".scheme." + sid + ".name", "scheme." + sid + ".name"},
				})
			}
		}
		localeov.ApplyFields(list, targets)
	}
	return out
}
