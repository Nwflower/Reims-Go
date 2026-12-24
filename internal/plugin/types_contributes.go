package plugin

import "github.com/Nwflower/reims-go/pkg/pluginproto"

// Contributes enumerates all extension-point declarations in plugin.json (§4.2).
type Contributes struct {
	Themes         []ThemeContribution         `json:"themes,omitempty"`
	Channels       []ChannelContribution       `json:"channels,omitempty"`
	UIScripts      []UIScriptContribution      `json:"uiScripts,omitempty"`
	Locales        []LocaleContribution        `json:"locales,omitempty"`
	InputFilters   []InputFilterContribution   `json:"inputFilters,omitempty"`
	VMTemplates    []VMTemplateContribution    `json:"vmTemplates,omitempty"`
	RuntimeSources []RuntimeSourceContribution `json:"runtimeSources,omitempty"`
	RuntimeKinds   []RuntimeKindContribution   `json:"runtimeKinds,omitempty"`
	Runtimes       []RuntimePackContribution   `json:"runtimes,omitempty"`
	GuestDrivers   []GuestDriverContribution   `json:"guestDrivers,omitempty"`
	Downloaders    []DownloaderContribution    `json:"downloaders,omitempty"`
	Hooks          []HookContribution          `json:"hooks,omitempty"`
	RuleHooks      []RuleHook                  `json:"ruleHooks,omitempty"`
	Commands       []CommandContribution       `json:"commands,omitempty"`
	Menus          []MenuContribution          `json:"menus,omitempty"`
	VMCards        []VMCardContribution        `json:"vmCards,omitempty"`
	SettingsPages  []SettingsPageContribution  `json:"settingsPages,omitempty"`
	StatusItems    []StatusItemContribution    `json:"statusItems,omitempty"`
	Panels         []PanelContribution         `json:"panels,omitempty"`
	ImageSources   []ImageSourceContribution   `json:"imageSources,omitempty"`
	AutoInstallers []AutoInstallerContribution `json:"autoInstallers,omitempty"`
	Views          []ViewContribution          `json:"views,omitempty"`
	Diagnostics    []DiagnosticsContribution   `json:"diagnostics,omitempty"`

	// NetworkProviders lists the VM uplinks a Sidecar serves (see network_provider.go).
	NetworkProviders []NetworkProviderContribution `json:"networkProviders,omitempty"`
}

// NetworkProviderContribution declares one uplink a VM can use as its only
// network. The host lists it next to its own network modes.
type NetworkProviderContribution struct {
	ID          string        `json:"id"`
	Title       LocalizedText `json:"title"`
	Description LocalizedText `json:"description,omitempty"`
	PluginID    string        `json:"pluginId,omitempty"`
}

// ChannelContribution declares a framed message channel exposed through
// `reims-go plugin connect`. The host validates the declaration before it
// forwards any client data to the Sidecar.
type ChannelContribution struct {
	ID      string `json:"id"`
	Framing string `json:"framing"`
}

// DownloaderContribution registers a pluggable file/region downloader (Builtin or L3 Sidecar).
type DownloaderContribution struct {
	ID       string        `json:"id"`
	Name     LocalizedText `json:"name"`
	Priority int           `json:"priority,omitempty"`
	PluginID string        `json:"pluginId,omitempty"`
}

// ThemeContribution describes a L1 token/style theme or tier-3 interactive theme (§5.1).
type ThemeContribution struct {
	ID          string            `json:"id"`
	Name        LocalizedText     `json:"name"`
	Description LocalizedText     `json:"description,omitempty"`
	Appearance  string            `json:"appearance,omitempty"` // "light" | "dark" | "both"
	Seeds       map[string]string `json:"seeds,omitempty"`
	Schemes     []ThemeScheme     `json:"schemes,omitempty"`
	DeriveRules []TokenDeriveRule `json:"deriveRules,omitempty"`
	Tokens      map[string]string `json:"tokens,omitempty"`
	DarkTokens  map[string]string `json:"darkTokens,omitempty"`
	Fonts       []ThemeFont       `json:"fonts,omitempty"`
	Icons       map[string]string `json:"icons,omitempty"`
	BrandMark   string            `json:"brandMark,omitempty"`
	Background  string            `json:"background,omitempty"`
	Stylesheet  string            `json:"stylesheet,omitempty"` // relative path inside package
	Decorations []ThemeDecoration `json:"decorations,omitempty"`
	UIScript    string            `json:"uiScript,omitempty"` // requires ui:script
	Layout      *ThemeLayout      `json:"layout,omitempty"`
	PluginID    string            `json:"pluginId,omitempty"`
}

// ThemeScheme is a named seed-color preset inside a theme pack.
type ThemeScheme struct {
	ID         string            `json:"id"`
	Name       LocalizedText     `json:"name"`
	Appearance string            `json:"appearance,omitempty"` // "light" | "dark" | "both"
	Seeds      map[string]string `json:"seeds"`
}

// TokenDeriveRule derives a CSS custom property from a seed color using
// declarative lightness/chroma/alpha adjustments per light/dark appearance.
type TokenDeriveRule struct {
	Token      string  `json:"token"`
	FromSeed   string  `json:"fromSeed"`
	Appearance string  `json:"appearance,omitempty"` // "" (both) | "light" | "dark"
	Lightness  float64 `json:"lightness,omitempty"`  // delta in [-1, 1]
	Chroma     float64 `json:"chroma,omitempty"`     // scale multiplier (0 = unchanged)
	Alpha      float64 `json:"alpha,omitempty"`      // 0 = opaque / unchanged, (0,1] sets alpha
}

// ThemeFont declares a bundled font face.
type ThemeFont struct {
	Family       string `json:"family"`
	File         string `json:"file"`
	Weight       string `json:"weight,omitempty"`
	Style        string `json:"style,omitempty"`
	UnicodeRange string `json:"unicodeRange,omitempty"`
}

// ThemeDecoration defines a declarative state-driven sprite/frame decoration anchored to a slot.
type ThemeDecoration struct {
	ID     string                 `json:"id"`
	Slot   string                 `json:"slot"` // e.g. "sidebar.footer", "vm.preview.br"
	Width  int                    `json:"width,omitempty"`
	Height int                    `json:"height,omitempty"`
	Alt    LocalizedText          `json:"alt,omitempty"`
	States []ThemeDecorationState `json:"states"`
}

// ThemeDecorationState maps a state expression (e.g. "vmState==running") to a static/animated asset.
type ThemeDecorationState struct {
	When   string   `json:"when"` // "default", "vmState==running", "busy==true", etc.
	Asset  string   `json:"asset,omitempty"`
	Frames []string `json:"frames,omitempty"`
	FPS    int      `json:"fps,omitempty"`
}

// UIScriptContribution registers a trusted interactive theme script.
type UIScriptContribution struct {
	ID       string `json:"id"`
	ThemeID  string `json:"themeId"`
	Script   string `json:"script"`
	PluginID string `json:"pluginId,omitempty"`
}

// PluginManifestOverride translates manifest metadata of a target third-party plugin.
type PluginManifestOverride struct {
	Name        string            `json:"name,omitempty"`
	Description string            `json:"description,omitempty"`
	Fields      map[string]string `json:"fields,omitempty"` // "settingKey.title", "settingKey.description", "commandId.title", etc.
}

// PluginLocaleOverride allows an independent Language Pack plugin to localize
// another plugin's manifest metadata and private message namespace (VS Code style).
type PluginLocaleOverride struct {
	Manifest     *PluginManifestOverride `json:"manifest,omitempty"`
	ManifestFile string                  `json:"manifestFile,omitempty"`
	Messages     map[string]string       `json:"messages,omitempty"`
	MessagesFile string                  `json:"messagesFile,omitempty"`
}

// ResolvedLocaleFont is a ready-to-load @font-face descriptor served via AssetServer.
type ResolvedLocaleFont struct {
	Family       string `json:"family"`
	URL          string `json:"url"`
	Weight       string `json:"weight,omitempty"`
	Style        string `json:"style,omitempty"`
	UnicodeRange string `json:"unicodeRange,omitempty"`
}

// LocaleContribution registers additional UI and/or backend/CLI translations,
// optional bundled CJK/regional WebFonts, and cross-plugin translation overrides.
type LocaleContribution struct {
	Locale          string                          `json:"locale"`
	Label           string                          `json:"label,omitempty"`
	Fallback        string                          `json:"fallback,omitempty"`
	Priority        int                             `json:"priority,omitempty"`
	File            string                          `json:"file,omitempty"`
	BackendFile     string                          `json:"backendFile,omitempty"`
	Files           map[string]string               `json:"files,omitempty"` // domain -> relative JSON path (core, vm, wizard, settings, plugins, native, macosGlossary)
	Messages        map[string]string               `json:"messages,omitempty"`
	Backend         map[string]string               `json:"backend,omitempty"`
	Fonts           []ThemeFont                     `json:"fonts,omitempty"`
	PluginOverrides map[string]PluginLocaleOverride `json:"pluginOverrides,omitempty"`
	PluginID        string                          `json:"pluginId,omitempty"`
	TrustRank       int                             `json:"-"`
}

// ResolvedLocalePack is the merged, ready-to-use UI language pack contributed
// by one or more active plugins for a single canonical locale tag.
type ResolvedLocalePack struct {
	Locale         string                       `json:"locale"`
	Label          string                       `json:"label"`
	Fallback       string                       `json:"fallback,omitempty"`
	HasUIMessages  bool                         `json:"has_ui_messages,omitempty"`
	Messages       map[string]string            `json:"messages,omitempty"`
	PluginMessages map[string]map[string]string `json:"plugin_messages,omitempty"`
	Fonts          []ResolvedLocaleFont         `json:"fonts,omitempty"`
	PluginIDs      []string                     `json:"pluginIds,omitempty"`
}

// InputFilterContribution declares a host-side input filter rule (§5.4).
type InputFilterContribution struct {
	ID         string        `json:"id"`
	Event      string        `json:"event"`                // "mouse_wheel"
	Axis       string        `json:"axis,omitempty"`       // "vertical" | "horizontal" | "both"
	Transform  string        `json:"transform"`            // "invert"
	Scope      string        `json:"scope"`                // "vm_foreground"
	SettingKey string        `json:"settingKey,omitempty"` // VM-scoped boolean key
	HorizKey   string        `json:"horizontalKey,omitempty"`
	VertKey    string        `json:"verticalKey,omitempty"`
	Name       LocalizedText `json:"name,omitempty"`
	PluginID   string        `json:"pluginId,omitempty"`
}

// VMTemplateContribution contributes a VM creation preset.
type VMTemplateContribution struct {
	ID          string         `json:"id"`
	DriverID    string         `json:"driverId,omitempty"`
	Name        LocalizedText  `json:"name"`
	Description LocalizedText  `json:"description,omitempty"`
	Defaults    map[string]any `json:"defaults,omitempty"`
	PluginID    string         `json:"pluginId,omitempty"`
}

// RuntimeSourceContribution contributes an additional runtime download mirror/source.
type RuntimeSourceContribution struct {
	ID        string        `json:"id"`
	Kind      string        `json:"kind"`
	Name      LocalizedText `json:"name"`
	IndexURL  string        `json:"indexUrl"`
	Channel   string        `json:"channel,omitempty"`
	License   string        `json:"license,omitempty"`
	Publisher string        `json:"publisher,omitempty"`
	PluginID  string        `json:"pluginId,omitempty"`
}

// RuntimeKindContribution registers a new runtime kind (e.g. "qemu-ovmf").
type RuntimeKindContribution struct {
	Kind              string        `json:"kind"`
	Name              LocalizedText `json:"name"`
	Description       LocalizedText `json:"description,omitempty"`
	RequiredFiles     []string      `json:"requiredFiles,omitempty"`
	DefaultAPIVer     string        `json:"defaultApiVersion,omitempty"`
	ControlExecutable string        `json:"controlExecutable,omitempty"`
	UtilityExecutable string        `json:"utilityExecutable,omitempty"`
	ControlQemuEnv    string        `json:"controlQemuEnv,omitempty"`
	PluginID          string        `json:"pluginId,omitempty"`
}

// RuntimePackContribution declares an archive/binary runtime package inside a plugin.
type RuntimePackContribution struct {
	Kind         string   `json:"kind"`
	Version      string   `json:"version"`
	RuntimeAPI   string   `json:"runtimeApi"`
	Capabilities []string `json:"capabilities,omitempty"`
	Dir          string   `json:"dir,omitempty"`
	PluginID     string   `json:"pluginId,omitempty"`
}

// GuestDriverContribution declares a guest VM driver provided by an L3 Sidecar or builtin.
type GuestDriverContribution struct {
	ID              string          `json:"id"`
	Name            LocalizedText   `json:"name"`
	Description     LocalizedText   `json:"description,omitempty"`
	RuntimeKind     string          `json:"runtimeKind"`
	RuntimeAPIRange string          `json:"runtimeApiRange,omitempty"`
	Capabilities    []string        `json:"capabilities,omitempty"`
	VMRoots         []string        `json:"vmRoots,omitempty"` // slash-separated paths relative to DataRoot
	CreateSchema    *SettingsSchema `json:"createSchema,omitempty"`
	SettingsSchema  *SettingsSchema `json:"settingsSchema,omitempty"`
	// ConsoleEndpoint selects who serves screenshots and input: "qmp" (the
	// host's QMP proxy, default) or "driver". Experimental until the console
	// router lands.
	ConsoleEndpoint string `json:"consoleEndpoint,omitempty"`
	// PasteCombo is the key combination that pastes in the guest, such as
	// "meta_l+v" or "ctrl+v".
	PasteCombo string `json:"pasteCombo,omitempty"`
	Keymap     string `json:"keymap,omitempty"`
	PluginID   string `json:"pluginId,omitempty"`
}

// VMRef identifies a VM by owning driver and name on the Sidecar wire.
type VMRef = pluginproto.VMRef

// VMEndpoint is one way to reach a guest, as a Sidecar reports it. The
// internal/driver package validates and acts on it.
type VMEndpoint = pluginproto.VMEndpoint

// GuestOSInfo describes the guest operating system on the Sidecar wire.
type GuestOSInfo = pluginproto.GuestOSInfo

// ReportedVMState is the payload of `host/vm.reportState`.
type ReportedVMState = pluginproto.ReportedVMState

// HookContribution subscribes a Sidecar or L2 script to a lifecycle event.
type HookContribution struct {
	Event    string `json:"event"`
	Priority int    `json:"priority,omitempty"`
	Blocking bool   `json:"blocking,omitempty"`
	PluginID string `json:"pluginId,omitempty"`
}

// CommandContribution exposes a command callable via CLI (`plugin run`) or GUI menu.
type CommandContribution struct {
	ID          string        `json:"id"`
	Title       LocalizedText `json:"title"`
	Description LocalizedText `json:"description,omitempty"`
	PluginID    string        `json:"pluginId,omitempty"`
}

// MenuContribution contributes a button/menu item to a declared UI slot (e.g. vm.toolbar).
type MenuContribution struct {
	ID       string        `json:"id"`
	Slot     string        `json:"slot"` // "vm.toolbar"
	Command  string        `json:"command"`
	Title    LocalizedText `json:"title"`
	When     string        `json:"when,omitempty"`
	PluginID string        `json:"pluginId,omitempty"`
}

// VMCardContribution contributes key-value info to `vm.card`.
type VMCardContribution struct {
	ID       string        `json:"id"`
	Title    LocalizedText `json:"title"`
	Value    LocalizedText `json:"value,omitempty"`
	Badge    string        `json:"badge,omitempty"` // "ok" | "warn" | "idle" | "error"
	When     string        `json:"when,omitempty"`
	PluginID string        `json:"pluginId,omitempty"`
}

// SettingsPageContribution declares a plugin settings group.
type SettingsPageContribution struct {
	ID       string        `json:"id"`
	Title    LocalizedText `json:"title"`
	Group    string        `json:"group,omitempty"` // e.g. "keyboard", "collaboration", "general"
	Scope    string        `json:"scope,omitempty"` // "app" | "vm"
	PluginID string        `json:"pluginId,omitempty"`
}

// StatusItemContribution contributes an item to `statusbar.right`.
type StatusItemContribution struct {
	ID       string        `json:"id"`
	Slot     string        `json:"slot"` // "statusbar.right"
	Text     LocalizedText `json:"text"`
	Tooltip  LocalizedText `json:"tooltip,omitempty"`
	Command  string        `json:"command,omitempty"`
	PluginID string        `json:"pluginId,omitempty"`
}

// PanelContribution declares an L4 sandboxed iframe panel in a declared slot.
type PanelContribution struct {
	ID       string        `json:"id"`
	Slot     string        `json:"slot"` // "settings.plugin" | "vm.card" | "sidebar.footer"
	Title    LocalizedText `json:"title"`
	Entry    string        `json:"entry"` // relative HTML file under entry.panelDir
	Height   int           `json:"height,omitempty"`
	PluginID string        `json:"pluginId,omitempty"`
}

// ImageSourceContribution registers a tab entry in the top-level Images page
// segmented control. External plugins provide a sandboxed L4 iframe Entry under
// entry.panelDir; compiled-in builtins may set Native to mount a host view.
type ImageSourceContribution struct {
	ID          string        `json:"id"`
	Title       LocalizedText `json:"title"`
	Description LocalizedText `json:"description,omitempty"`
	Order       int           `json:"order,omitempty"`
	Entry       string        `json:"entry,omitempty"`
	Height      int           `json:"height,omitempty"`
	Native      string        `json:"native,omitempty"`
	PluginID    string        `json:"pluginId,omitempty"`
}

// AutoInstallerContribution declares a built-in or Sidecar-backed unattended
// guest installer (such as local-vision macOS setup). Host UI and CLI discover
// enabled contributions by guest family and leave zero residue when disabled.
type AutoInstallerContribution struct {
	ID                       string        `json:"id"`
	Title                    LocalizedText `json:"title"`
	Description              LocalizedText `json:"description,omitempty"`
	GuestFamilies            []string      `json:"guestFamilies"`
	RequiresOfflineInstaller bool          `json:"requiresOfflineInstaller,omitempty"`
	SecretSetting            string        `json:"secretSetting,omitempty"`
	PluginID                 string        `json:"pluginId,omitempty"`
}

// ViewContribution declares a sandboxed iframe view with its own page, tab or
// dialog (§5.6). Entry is relative to entry.panelDir; Location is one of
// ViewLocationCatalog.
type ViewContribution struct {
	ID       string        `json:"id"`
	Title    LocalizedText `json:"title"`
	Icon     string        `json:"icon,omitempty"` // packaged monochrome SVG, tinted by the host
	Location string        `json:"location"`       // "sidebar" | "vm.tab" | "settings" | "dialog"
	Entry    string        `json:"entry"`
	Order    int           `json:"order,omitempty"`
	When     string        `json:"when,omitempty"`
	MinWidth int           `json:"minWidth,omitempty"`
	PluginID string        `json:"pluginId,omitempty"`
}

// ThemeLayout declares layout options of a theme (§5.1). Values come from
// ThemeLayoutCatalog; they move and size regions but never hide operation entries.
type ThemeLayout struct {
	SidebarPosition string `json:"sidebarPosition,omitempty"`
	SidebarMode     string `json:"sidebarMode,omitempty"`
	Density         string `json:"density,omitempty"`
	Titlebar        string `json:"titlebar,omitempty"`
}

// DiagnosticsContribution declares a diagnostics collector.
type DiagnosticsContribution struct {
	ID       string        `json:"id"`
	Title    LocalizedText `json:"title"`
	PluginID string        `json:"pluginId,omitempty"`
}
