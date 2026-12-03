// Single source of truth for UI Contract v2 (see docs/plugin-architecture.md).
// Renaming or removing any stable entry here is a uiApi major bump.
//
// Every entry is either stable or experimental. Stable entries must be emitted
// by the host (scripts/check-ui-contract.mjs fails the build otherwise) and are
// covered by the compatibility promise. Experimental entries are part of the
// published shape so plugins can be written against it, but the host does not
// render them yet: `plugin doctor` warns, and they carry no compatibility
// promise until promoted. Promote an entry by moving it into the stable list
// in the same change that renders it. The Go side mirrors slots, layout
// options, icon names and view locations in internal/plugin/contract.go, and a
// Go test keeps both in step.

export const UI_API_VERSION = '2.2.0' as const

export const UI_CONTRACT_PARTS = [
  'rg-p-shell',
  'rg-p-titlebar',
  'rg-p-brand',
  'rg-p-workspace',
  'rg-p-sidebar',
  'rg-p-sidebar-head',
  'rg-p-nav',
  'rg-p-main',
  'rg-p-vm-page',
  'rg-p-vm-header',
  'rg-p-vm-preview',
  'rg-p-vm-summary',
  'rg-p-statusbar',
  'rg-p-logpanel',
  'rg-p-settings',
  'rg-p-empty',
  // Control-level parts.
  'rg-p-nav-group',
  'rg-p-nav-item',
  'rg-p-button',
  'rg-p-icon-button',
  'rg-p-card',
  'rg-p-badge',
  'rg-p-tabs',
  'rg-p-tab',
  'rg-p-menu',
  'rg-p-menu-item',
  'rg-p-dialog',
  'rg-p-toast',
  'rg-p-tooltip',
  'rg-p-input',
  'rg-p-switch',
  'rg-p-progress',
  'rg-p-vm-actions',
  'rg-p-plugin-view',
] as const

export type UIContractPart = (typeof UI_CONTRACT_PARTS)[number]

export const UI_CONTRACT_PARTS_EXPERIMENTAL = [] as const

export const UI_CONTRACT_STATE_ATTRS = [
  'data-theme',
  'data-motion',
  'data-locale',
  'data-view',
  'data-vm-state',
  'data-busy',
  'data-has-error',
  'data-sidebar-collapsed',
  'data-safe-mode',
  // Set from the active theme layout options; absent with the built-in theme.
  'data-layout-sidebar',
  'data-layout-sidebar-mode',
  'data-layout-density',
  'data-layout-titlebar',
] as const

export const UI_CONTRACT_STATE_ATTRS_EXPERIMENTAL = [] as const

// Per-item state attributes, written as `<part>:<attribute>`.
export const UI_CONTRACT_ITEM_STATES = [
  'rg-p-nav-item:data-vm-state',
  'rg-p-nav-item:data-driver',
  'rg-p-nav-item:data-selected',
  'rg-p-nav-item:data-busy',
  'rg-p-nav-item:data-guest-family',
  'rg-p-nav-item:data-remote-control',
  'rg-p-vm-page:data-vm-state',
  'rg-p-vm-page:data-driver',
  'rg-p-vm-page:data-guest-family',
  'rg-p-vm-page:data-remote-control',
  'rg-p-button:data-variant',
  'rg-p-button:data-busy',
  'rg-p-icon-button:data-busy',
  'rg-p-dialog:data-tone',
  'rg-p-toast:data-tone',
] as const

export const UI_CONTRACT_ITEM_STATES_EXPERIMENTAL = [] as const

// Slot anchors (`data-rg-slot`) that decorations and UI SDK mounts can target.
// `nav.item.trailing` repeats once per VM entry, keyed by `data-rg-key`
// (the VM reference). Which plugin contributions a slot accepts is declared
// on the Go side.
export const UI_CONTRACT_SLOTS = [
  'titlebar.center',
  'sidebar.header',
  'sidebar.footer',
  'nav.item.trailing',
  'vm.header.trailing',
  'vm.toolbar',
  'vm.card',
  'vm.preview.tl',
  'vm.preview.tr',
  'vm.preview.bl',
  'vm.preview.br',
  'statusbar.left',
  'statusbar.right',
  'empty.state',
  'create.source',
  'settings.plugin',
] as const

export type UIContractSlot = (typeof UI_CONTRACT_SLOTS)[number]

export const UI_CONTRACT_SLOTS_EXPERIMENTAL = [] as const

// Full-window layers (`data-rg-layer`): never take pointer input or focus;
// animations freeze under reduced motion. Decorations and UI SDK mounts can
// target them like slots.
export const UI_CONTRACT_LAYERS = [
  'layer.background',
  'layer.overlay',
] as const

export type UIContractLayer = (typeof UI_CONTRACT_LAYERS)[number]

export const UI_CONTRACT_LAYERS_EXPERIMENTAL = [] as const

// Theme `layout` options, written as `<option>=<value>`; each becomes a
// data-layout-* attribute on <html>. They move and size regions only;
// operation entries always stay reachable.
export const UI_CONTRACT_LAYOUT_OPTIONS = [
  'sidebarPosition=left',
  'sidebarPosition=right',
  'sidebarMode=full',
  'sidebarMode=rail',
  'sidebarMode=floating',
  'density=compact',
  'density=regular',
  'density=comfortable',
  'titlebar=standard',
  'titlebar=compact',
] as const

export const UI_CONTRACT_LAYOUT_OPTIONS_EXPERIMENTAL = [] as const

// Icon names a theme can map to a packaged monochrome SVG via `icons`.
// Every name is rendered through <HostIcon> somewhere in the host.
export const UI_CONTRACT_ICONS = [
  'start',
  'stop',
  'force-stop',
  'restart',
  'suspend',
  'resume',
  'new-vm',
  'settings',
  'plugin',
  'folder',
  'logs',
  'screenshot',
  'fullscreen',
  'window',
  'snapshot',
  'clone',
  'delete',
  'info',
  'warning',
  'error',
  'vm.state.running',
  'vm.state.stopped',
  'vm.state.suspended',
  'vm.state.busy',
  'vm.state.error',
  'guest-linux',
  'guest-windows',
  'guest-android',
  'remote-desktop',
  'remote-control',
  'terminal',
] as const

export type UIContractIcon = (typeof UI_CONTRACT_ICONS)[number]

export const UI_CONTRACT_ICONS_EXPERIMENTAL = [] as const

// Where plugin `views` can appear.
export const UI_CONTRACT_VIEW_LOCATIONS = [
  'sidebar',
  'vm.tab',
  'settings',
  'dialog',
] as const

export const UI_CONTRACT_VIEW_LOCATIONS_EXPERIMENTAL = [] as const

// UI SDK event stream for interactive themes (`sdk.on(event, cb)`).
export const UI_CONTRACT_SDK_EVENTS = [
  'vm.stateChanged',
  'task.started',
  'task.progress',
  'task.finished',
  'toast.shown',
  'view.changed',
] as const

export type UIContractSDKEvent = (typeof UI_CONTRACT_SDK_EVENTS)[number]

export const UI_CONTRACT_SDK_EVENTS_EXPERIMENTAL = [] as const

export const UI_CONTRACT_TOKENS = [
  '--font-sans', '--font-cjk', '--font-mono',
  '--body-lh', '--heading-tracking',
  '--fs-11', '--fs-12', '--fs-13', '--fs-14', '--fs-15', '--fs-16', '--fs-20', '--fs-24',
  '--fw-regular', '--fw-medium', '--fw-strong',
  '--sp-1', '--sp-2', '--sp-3', '--sp-4', '--sp-5', '--sp-6', '--sp-8',
  '--r-sm', '--r-md', '--r-lg', '--r-xl',
  '--surface-0', '--surface-canvas', '--surface-sidebar-rail', '--surface-sidebar',
  '--surface-sidebar-border', '--surface-sidebar-shadow', '--surface-chrome',
  '--surface-statusbar', '--surface-1', '--surface-card-elevated', '--surface-2',
  '--surface-input', '--surface-hover', '--surface-active',
  '--border', '--border-strong', '--highlight-top', '--scrim',
  '--shadow-btn', '--shadow-card', '--shadow-overlay',
  '--blur-chrome', '--blur-overlay',
  '--text', '--text-2', '--text-3', '--text-code',
  '--accent', '--accent-hover', '--accent-text', '--accent-soft', '--accent-soft-text', '--focus-ring',
  '--status-running', '--status-busy', '--status-error', '--status-idle',
  '--ok-soft', '--ok-text', '--warn-soft', '--warn-text',
  '--danger', '--danger-soft', '--danger-border', '--danger-text',
  '--notice-soft', '--notice-border', '--seg-thumb',
  '--ease-out', '--ease-in-out', '--ease-spring',
  '--dur-press', '--dur-fast', '--dur', '--dur-modal', '--dur-toast',
  '--titlebar-h', '--logbar-h', '--sidebar-w', '--page-max',
] as const

export const UI_CONTRACT = {
  uiApi: UI_API_VERSION,
  parts: [...UI_CONTRACT_PARTS],
  stateAttrs: [...UI_CONTRACT_STATE_ATTRS],
  itemStates: [...UI_CONTRACT_ITEM_STATES],
  slots: [...UI_CONTRACT_SLOTS],
  layers: [...UI_CONTRACT_LAYERS],
  layoutOptions: [...UI_CONTRACT_LAYOUT_OPTIONS],
  icons: [...UI_CONTRACT_ICONS],
  viewLocations: [...UI_CONTRACT_VIEW_LOCATIONS],
  sdkEvents: [...UI_CONTRACT_SDK_EVENTS],
  tokens: [...UI_CONTRACT_TOKENS],
  experimental: {
    parts: [...UI_CONTRACT_PARTS_EXPERIMENTAL],
    stateAttrs: [...UI_CONTRACT_STATE_ATTRS_EXPERIMENTAL],
    itemStates: [...UI_CONTRACT_ITEM_STATES_EXPERIMENTAL],
    slots: [...UI_CONTRACT_SLOTS_EXPERIMENTAL],
    layers: [...UI_CONTRACT_LAYERS_EXPERIMENTAL],
    layoutOptions: [...UI_CONTRACT_LAYOUT_OPTIONS_EXPERIMENTAL],
    icons: [...UI_CONTRACT_ICONS_EXPERIMENTAL],
    viewLocations: [...UI_CONTRACT_VIEW_LOCATIONS_EXPERIMENTAL],
    sdkEvents: [...UI_CONTRACT_SDK_EVENTS_EXPERIMENTAL],
  },
}

// Stable host features advertised to themes through the UI SDK.
export const UI_CONTRACT_FEATURES: readonly string[] = [
  ...UI_CONTRACT_SLOTS.map((s) => `slot.${s}`),
  ...UI_CONTRACT_LAYERS,
  'theme.layout',
  'theme.icons',
  'theme.brandMark',
  'theme.decorations',
  ...UI_CONTRACT_SDK_EVENTS.map((e) => `sdk.event.${e}`),
]
