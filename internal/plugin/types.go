// Package plugin implements the Reims-Go plugin kernel: unified extension
// registry, reversible scopes, dependency-driven reconciliation, hook dispatch,
// start-intent argument ownership ledger, package lifecycle, security broker,
// L1 declarative rules, and L3 Sidecar supervision.
package plugin

import (
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/i18n"
)

const (
	// PluginAPIVersion is the host plugin API contract version (SemVer).
	PluginAPIVersion = "1.3.0"
	// UIAPIVersion is the frontend UI contract version (SemVer); the contract
	// itself lives in frontend/src/styles/ui-contract.ts (§5.1, §6.3).
	UIAPIVersion = "2.2.0"
	// BridgeAPIVersion is the plugin view/panel bridge protocol version (§5.6);
	// methods are listed in BridgeMethodCatalog.
	BridgeAPIVersion = "1.0.0"
	// ManifestSchemaVersion is the current plugin.json schema version.
	ManifestSchemaVersion = 1
)

// State represents the runtime lifecycle state of a plugin (§4.1).
type State string

const (
	StateOff      State = "off"
	StatePending  State = "pending"
	StateActive   State = "active"
	StateDegraded State = "degraded"
	StateFailed   State = "failed"
)

// TrustLevel classifies the provenance and signature trust of a plugin (§7.2).
type TrustLevel string

const (
	TrustOfficial  TrustLevel = "official"
	TrustVerified  TrustLevel = "verified"
	TrustCommunity TrustLevel = "community"
	TrustDev       TrustLevel = "dev"
)

// Tier identifies the execution isolation layer derived from package contents (§3.1).
type Tier string

const (
	TierBuiltin Tier = "builtin"
	TierL1      Tier = "L1"
	TierRuntime Tier = "runtime"
	TierL2      Tier = "L2"
	TierL3      Tier = "L3"
	TierL4      Tier = "L4"
)

// SourceKind distinguishes where a plugin came from.
type SourceKind string

const (
	SourceBuiltin SourceKind = "builtin"
	SourceBundled SourceKind = "bundled"
	SourceLocal   SourceKind = "local"
	SourceMarket  SourceKind = "market"
	SourceDevLink SourceKind = "dev"
)

// LocalizedText holds localized strings readable without executing code (§6.2).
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
	chain := i18n.FallbackChain(i18n.ResolveLocale(locale))
	for _, step := range chain {
		switch step {
		case i18n.EnXA:
			base := lt.EnUS
			if base == "" {
				base = lt.ZhCN
			}
			if base != "" {
				return i18n.PseudoLocalize(base)
			}
		case i18n.ZhCN:
			if lt.ZhCN != "" {
				return lt.ZhCN
			}
		case i18n.EnUS:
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
	canon, ok := i18n.ParseLocale(locale)
	if !ok {
		return
	}
	switch canon {
	case i18n.ZhCN:
		if lt.ZhCN == "" {
			lt.ZhCN = val
		}
	case i18n.EnUS:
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
	canon, ok := i18n.ParseLocale(locale)
	if !ok {
		return
	}
	switch canon {
	case i18n.ZhCN:
		lt.ZhCN = val
	case i18n.EnUS:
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

// Engines specifies host compatibility ranges checked before install (§6.2).
type Engines struct {
	ReimsGo   string `json:"reims-go,omitempty"`
	PluginAPI string `json:"pluginApi,omitempty"`
	UIAPI     string `json:"uiApi,omitempty"`
	BridgeAPI string `json:"bridgeApi,omitempty"`
}

// Entry declares executable/script/panel entrypoints. Tier is inferred from this (§6.2).
type Entry struct {
	Sidecar  string `json:"sidecar,omitempty"`
	Script   string `json:"script,omitempty"`
	PanelDir string `json:"panelDir,omitempty"`
	UIScript string `json:"uiScript,omitempty"`
}

// ServiceRequirement declares a service dependency with an optional SemVer range.
type ServiceRequirement struct {
	Service  string `json:"service"`
	Version  string `json:"version,omitempty"`
	Optional bool   `json:"optional,omitempty"`
}

// ServiceProvision declares a service provided by a plugin.
type ServiceProvision struct {
	Service string `json:"service"`
	Version string `json:"version"`
}

// Provenance records upstream build and source archive metadata (mandatory for runtime packages).
type Provenance struct {
	UpstreamRepo  string   `json:"upstreamRepo,omitempty"`
	Commit        string   `json:"commit,omitempty"`
	Patches       []string `json:"patches,omitempty"`
	PatchHashes   []string `json:"patchHashes,omitempty"`
	SourcePackage string   `json:"sourcePackage,omitempty"`
}

// Manifest is the declarative plugin.json descriptor (§6.2).
type Manifest struct {
	Schema         int                  `json:"schema"`
	ID             string               `json:"id"`
	Version        string               `json:"version"`
	Name           LocalizedText        `json:"name"`
	Description    LocalizedText        `json:"description"`
	Publisher      string               `json:"publisher,omitempty"`
	License        string               `json:"license,omitempty"`
	Homepage       string               `json:"homepage,omitempty"`
	Icon           *PluginIcon          `json:"icon,omitempty"`
	Engines        Engines              `json:"engines,omitempty"`
	Platforms      []string             `json:"platforms,omitempty"`
	L10n           string               `json:"l10n,omitempty"` // relative directory holding <locale>.json bundles for plugin:<id>:*
	Entry          Entry                `json:"entry,omitempty"`
	Contributes    Contributes          `json:"contributes,omitempty"`
	Requires       []ServiceRequirement `json:"requires,omitempty"`
	Provides       []ServiceProvision   `json:"provides,omitempty"`
	Permissions    []string             `json:"permissions,omitempty"`
	Activation     []string             `json:"activation,omitempty"`
	Settings       *SettingsSchema      `json:"settings,omitempty"`
	DefaultEnabled bool                 `json:"defaultEnabled,omitempty"`
	Provenance     *Provenance          `json:"provenance,omitempty"`
}

// InferTier derives the plugin's execution tier from manifest contents (never trusting self-claims).
func (m Manifest) InferTier(isBuiltin bool) Tier {
	if isBuiltin {
		return TierBuiltin
	}
	if strings.TrimSpace(m.Entry.Sidecar) != "" {
		return TierL3
	}
	if strings.TrimSpace(m.Entry.Script) != "" {
		return TierL2
	}
	if strings.TrimSpace(m.Entry.PanelDir) != "" || len(m.Contributes.Panels) > 0 || len(m.Contributes.ImageSources) > 0 {
		return TierL4
	}
	if len(m.Contributes.Runtimes) > 0 {
		return TierRuntime
	}
	return TierL1
}

// SettingsSchema is a JSON Schema subset with Reims-Go extensions (§6.2).
type SettingsSchema struct {
	Title      LocalizedText              `json:"title,omitempty"`
	Group      string                     `json:"x-group,omitempty"` // e.g. "keyboard", "collaboration"
	Scope      string                     `json:"x-scope,omitempty"` // "app" | "vm" | "both"
	Properties map[string]SettingProperty `json:"properties"`
	Order      []string                   `json:"x-order,omitempty"`
}

// SettingProperty describes one configurable field.
type SettingProperty struct {
	Type        string          `json:"type"`                    // "boolean" | "string" | "number" | "integer"
	FilePattern string          `json:"x-filePattern,omitempty"` // native picker for built-in create forms only
	Title       LocalizedText   `json:"title"`
	Description LocalizedText   `json:"description,omitempty"`
	Default     any             `json:"default,omitempty"`
	Enum        []string        `json:"enum,omitempty"`
	EnumLabels  []LocalizedText `json:"x-enumLabels,omitempty"`
	Minimum     *float64        `json:"minimum,omitempty"`
	Maximum     *float64        `json:"maximum,omitempty"`
	Secret      bool            `json:"x-secret,omitempty"`
	Effect      string          `json:"x-effect,omitempty"` // "immediate" | "next_start"
	Scope       string          `json:"x-scope,omitempty"`  // "app" | "vm" | "both"
	Group       string          `json:"x-group,omitempty"`  // VM settings section id
	Required    bool            `json:"required,omitempty"`
}

// PermissionLevel categorizes permission risk (§7.1).
type PermissionLevel string

const (
	PermLow       PermissionLevel = "low"
	PermMedium    PermissionLevel = "medium"
	PermHigh      PermissionLevel = "high"
	PermForbidden PermissionLevel = "forbidden"
)

// PermissionSpec classifies a declared permission string.
type PermissionSpec struct {
	Name  string          `json:"name"`
	Level PermissionLevel `json:"level"`
}

// ClassifyPermission returns the risk tier of a permission per §7.1.
func ClassifyPermission(perm string) PermissionLevel {
	p := strings.TrimSpace(perm)
	switch p {
	case "vm:read", "ui:notify", "task:progress", "fs:plugin_data", "log:read":
		return PermLow
	case "vm:intent", "runtime:source", "ui:slot", "input:filter", "fs:pick":
		return PermMedium
	case "driver:vm", "runtime:provider", "process:spawn", "vm:control", "vm:screen",
		"qmp:write", "fs:vm_dir", "fs:shared", "host:clipboard", "ui:script":
		return PermHigh
	}
	if strings.HasPrefix(p, "net:") && len(p) > len("net:") {
		return PermMedium
	}
	return PermForbidden
}

// HasHighRiskPermission returns all high-risk permissions in perms.
func HighRiskPermissions(perms []string) []string {
	var out []string
	for _, p := range perms {
		if ClassifyPermission(p) == PermHigh {
			out = append(out, p)
		}
	}
	return out
}

// ForbiddenPermissions returns any unrecognized/forbidden permissions in perms.
func ForbiddenPermissions(perms []string) []string {
	var out []string
	for _, p := range perms {
		if ClassifyPermission(p) == PermForbidden {
			out = append(out, p)
		}
	}
	return out
}

// DeclaredUISlots lists the host-declared UI slots and their max item caps
// (§4.2), derived from UISlotCatalog.
var DeclaredUISlots = func() map[string]int {
	out := make(map[string]int, len(UISlotCatalog))
	for id, spec := range UISlotCatalog {
		out[id] = spec.Max
	}
	return out
}()

// IsDeclaredSlot checks whether slot is a host-recognized UI slot.
func IsDeclaredSlot(slot string) bool {
	_, ok := UISlotCatalog[slot]
	return ok
}

// PluginInfo is the read-only UI/CLI view of an installed or builtin plugin.
type PluginInfo struct {
	ID                  string           `json:"id"`
	Version             string           `json:"version"`
	Name                LocalizedText    `json:"name"`
	Description         LocalizedText    `json:"description"`
	Publisher           string           `json:"publisher,omitempty"`
	License             string           `json:"license,omitempty"`
	Homepage            string           `json:"homepage,omitempty"`
	Icon                *PluginIcon      `json:"icon,omitempty"`
	Source              SourceKind       `json:"source"`
	Trust               TrustLevel       `json:"trust"`
	Tier                Tier             `json:"tier"`
	State               State            `json:"state"`
	Enabled             bool             `json:"enabled"`
	Removable           bool             `json:"removable"`
	System              bool             `json:"system,omitempty"`
	InUse               bool             `json:"in_use"`
	Error               string           `json:"error,omitempty"`
	DegradedReason      string           `json:"degraded_reason,omitempty"`
	RuntimeWarning      string           `json:"runtime_warning,omitempty"`
	Permissions         []PermissionSpec `json:"permissions,omitempty"`
	ApprovedPermissions []string         `json:"approved_permissions,omitempty"`
	NeedsApproval       bool             `json:"needs_approval"`
	Risks               []string         `json:"risks,omitempty"`
	Locales             []string         `json:"locales,omitempty"` // UI languages the plugin contributes
	Requires            []string         `json:"requires,omitempty"`
	Provides            []string         `json:"provides,omitempty"`
	Settings            *SettingsSchema  `json:"settings,omitempty"`
	InstallDir          string           `json:"install_dir,omitempty"`
	EntryHash           string           `json:"entry_hash,omitempty"`
	EntryPath           string           `json:"entry_path,omitempty"`
	LogPath             string           `json:"log_path,omitempty"`
	UpdatedAt           time.Time        `json:"updated_at,omitempty"`
}

// DiagnosticsEntry is one redacted diagnostic section contributed by a plugin.
type DiagnosticsEntry struct {
	PluginID string         `json:"plugin_id"`
	Title    string         `json:"title"`
	Data     map[string]any `json:"data,omitempty"`
	Text     string         `json:"text,omitempty"`
}
