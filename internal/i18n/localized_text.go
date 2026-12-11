package i18n

import (
	"encoding/json"
	"sort"
	"strings"
)

// LocalizedText holds localized strings readable without executing code.
// ZhCN and EnUS remain first-class fields for backward compatibility; any other
// BCP-47 locale tags (e.g. "ja-JP", "zh-TW") are stored in Extra.
type LocalizedText struct {
	ZhCN  string            `json:"zh-CN,omitempty"`
	EnUS  string            `json:"en-US,omitempty"`
	Extra map[string]string `json:"extra,omitempty"`
}

// HasAny reports whether at least one localized string is non-empty.
func (lt LocalizedText) HasAny() bool {
	if lt.ZhCN != "" || lt.EnUS != "" {
		return true
	}
	for _, v := range lt.Extra {
		if strings.TrimSpace(v) != "" {
			return true
		}
	}
	return false
}

// Get returns the best localized string for locale using Reims-Go's multi-hop
// fallback chain (e.g. zh-HK -> zh-TW -> zh-CN -> en-US) and en-XA pseudo-locale.
func (lt LocalizedText) Get(locale string) string {
	chain := FallbackChain(ResolveLocale(locale))
	for _, step := range chain {
		switch step {
		case EnXA:
			base := lt.EnUS
			if base == "" {
				base = lt.ZhCN
			}
			if base != "" {
				return PseudoLocalize(base)
			}
		case ZhCN:
			if lt.ZhCN != "" {
				return lt.ZhCN
			}
		case EnUS:
			if lt.EnUS != "" {
				return lt.EnUS
			}
		default:
			if v := lt.Extra[string(step)]; v != "" {
				return v
			}
		}
	}
	if len(lt.Extra) > 0 {
		keys := make([]string, 0, len(lt.Extra))
		for k := range lt.Extra {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if v := lt.Extra[k]; v != "" {
				return v
			}
		}
	}
	return ""
}

// SetIfEmpty assigns a localized value only when the target locale slot is empty.
func (lt *LocalizedText) SetIfEmpty(locale, val string) {
	if lt == nil || strings.TrimSpace(val) == "" {
		return
	}
	canon, ok := ParseLocale(locale)
	if !ok {
		return
	}
	switch canon {
	case ZhCN:
		if lt.ZhCN == "" {
			lt.ZhCN = val
		}
	case EnUS:
		if lt.EnUS == "" {
			lt.EnUS = val
		}
	default:
		if lt.Extra[string(canon)] == "" {
			if lt.Extra == nil {
				lt.Extra = make(map[string]string)
			}
			lt.Extra[string(canon)] = val
		}
	}
}

// Set assigns a localized value for a canonical BCP-47 locale tag.
func (lt *LocalizedText) Set(locale, val string) {
	if lt == nil || strings.TrimSpace(val) == "" {
		return
	}
	canon, ok := ParseLocale(locale)
	if !ok {
		return
	}
	switch canon {
	case ZhCN:
		lt.ZhCN = val
	case EnUS:
		lt.EnUS = val
	default:
		if lt.Extra == nil {
			lt.Extra = make(map[string]string)
		}
		lt.Extra[string(canon)] = val
	}
}

// UnmarshalJSON accepts a plain string or an object {"zh-CN": ..., "en-US": ..., "<bcp47>": ...}.
func (lt *LocalizedText) UnmarshalJSON(data []byte) error {
	var plain string
	if err := json.Unmarshal(data, &plain); err == nil {
		lt.ZhCN = plain
		lt.EnUS = plain
		lt.Extra = nil
		return nil
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	out := LocalizedText{}
	for k, v := range raw {
		if k == "extra" {
			var extra map[string]string
			if err := json.Unmarshal(v, &extra); err == nil {
				for ek, ev := range extra {
					out.Set(ek, ev)
				}
			}
			continue
		}
		var s string
		if err := json.Unmarshal(v, &s); err != nil || s == "" {
			continue
		}
		out.Set(k, s)
	}
	*lt = out
	return nil
}
