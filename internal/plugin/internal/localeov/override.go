package localeov

import (
	"slices"
	"strconv"
	"strings"

	"github.com/Nwflower/reims-go/internal/i18n"
)

// Entry holds one resolved manifest override from an enabled Language Pack.
type Entry struct {
	Locale      string
	Privileged  bool
	Name        string
	Description string
	Fields      map[string]string
}

// FieldTarget pairs a mutable LocalizedText with candidate override field keys.
// When Optional is true and the original text has no base translation at all,
// overrides are skipped so an empty upstream description never leaks another
// locale into en-US/zh-CN fallback lookups.
type FieldTarget struct {
	Text     *i18n.LocalizedText
	Keys     []string
	Optional bool
}

// Apply writes val into lt for locale, respecting trust privilege.
func Apply(lt *i18n.LocalizedText, locale, val string, privileged bool) {
	if privileged {
		lt.Set(locale, val)
	} else {
		lt.SetIfEmpty(locale, val)
	}
}

// Clone deep-copies a LocalizedText so overrides never mutate shared state.
func Clone(lt i18n.LocalizedText) i18n.LocalizedText {
	out := i18n.LocalizedText{ZhCN: lt.ZhCN, EnUS: lt.EnUS}
	if len(lt.Extra) > 0 {
		out.Extra = make(map[string]string, len(lt.Extra))
		for k, v := range lt.Extra {
			out.Extra[k] = v
		}
	}
	return out
}

// FirstField returns the first non-empty trimmed value from fields among keys.
func FirstField(fields map[string]string, keys ...string) string {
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

// SchemaTitleKeys returns ordered candidate keys for a settings schema title.
func SchemaTitleKeys(prefixes []string) []string {
	keys := make([]string, 0, len(prefixes)+1)
	seen := make(map[string]bool, len(prefixes)+1)
	add := func(k string) {
		if !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	for _, p := range prefixes {
		if p = strings.TrimSpace(p); p != "" {
			if p == "setting" {
				add("settings.title")
			} else {
				add(p + ".title")
			}
		}
	}
	add("settings.title")
	return keys
}

// SchemaFieldKeys returns ordered candidate keys for a schema property field.
func SchemaFieldKeys(pk, suffix string, prefixes []string) []string {
	keys := make([]string, 0, len(prefixes)+2)
	seen := make(map[string]bool, len(prefixes)+2)
	add := func(k string) {
		if !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	for _, p := range prefixes {
		if p = strings.TrimSpace(p); p != "" {
			add(p + "." + pk + "." + suffix)
		}
	}
	add("setting." + pk + "." + suffix)
	add(pk + "." + suffix)
	return keys
}

// ApplyText returns a copy of lt with field keys (and optionally Entry.Name) applied.
func ApplyText(lt i18n.LocalizedText, list []Entry, includeName bool, keys ...string) i18n.LocalizedText {
	if len(list) == 0 {
		return lt
	}
	cp := Clone(lt)
	for _, r := range list {
		v := FirstField(r.Fields, keys...)
		if v == "" && includeName {
			v = strings.TrimSpace(r.Name)
		}
		if v != "" {
			Apply(&cp, r.Locale, v, r.Privileged)
		}
	}
	return cp
}

// ApplyNameDescription clones and applies Entry.Name and (when present) Entry.Description.
func ApplyNameDescription(name, desc *i18n.LocalizedText, list []Entry) {
	*name = Clone(*name)
	*desc = Clone(*desc)
	hasDesc := desc.HasAny()
	for _, r := range list {
		if r.Name != "" {
			Apply(name, r.Locale, r.Name, r.Privileged)
		}
		if hasDesc && r.Description != "" {
			Apply(desc, r.Locale, r.Description, r.Privileged)
		}
	}
}

// ApplyFields clones each target text and applies matching override entries.
func ApplyFields(list []Entry, targets []FieldTarget) {
	for _, t := range targets {
		*t.Text = Clone(*t.Text)
		if t.Optional && !t.Text.HasAny() {
			continue
		}
		for _, r := range list {
			if v := FirstField(r.Fields, t.Keys...); v != "" {
				Apply(t.Text, r.Locale, v, r.Privileged)
			}
		}
	}
}

// ApplyEnumLabels clones existing enum labels and applies per-value or per-index
// overrides, synthesizing EnUS-seeded entries from enum when needed.
func ApplyEnumLabels(labels []i18n.LocalizedText, enum []string, pk string, list []Entry, prefixes []string) []i18n.LocalizedText {
	var out []i18n.LocalizedText
	if len(labels) > 0 {
		out = slices.Clone(labels)
		for i := range out {
			out[i] = Clone(out[i])
		}
	}
	enumCount := max(len(out), len(enum))
	if enumCount == 0 {
		return out
	}
	for _, r := range list {
		for idx := 0; idx < enumCount; idx++ {
			var enumKeys []string
			if idx < len(enum) {
				if ev := strings.TrimSpace(enum[idx]); ev != "" {
					enumKeys = append(enumKeys, SchemaFieldKeys(pk, "enum."+ev, prefixes)...)
				}
			}
			enumKeys = append(enumKeys, SchemaFieldKeys(pk, "enumLabels."+strconv.Itoa(idx), prefixes)...)
			if v := FirstField(r.Fields, enumKeys...); v != "" {
				if len(out) < enumCount {
					grown := make([]i18n.LocalizedText, enumCount)
					copy(grown, out)
					for j := len(out); j < len(enum); j++ {
						grown[j] = i18n.LocalizedText{EnUS: enum[j]}
					}
					out = grown
				}
				Apply(&out[idx], r.Locale, v, r.Privileged)
			}
		}
	}
	return out
}

// LocalizeItems clones items and applies matching overrides to each item's targets.
func LocalizeItems[T any](items []T, ovs map[string][]Entry, targets func(*T) (pluginID string, list []FieldTarget)) []T {
	if len(ovs) == 0 || len(items) == 0 {
		return items
	}
	out := slices.Clone(items)
	for i := range out {
		pluginID, list := targets(&out[i])
		if entries := ovs[pluginID]; len(entries) > 0 {
			ApplyFields(entries, list)
		}
	}
	return out
}
