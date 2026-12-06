// Lazy-loaded interactive theme UI SDK (see docs/plugin-architecture.md).
// Loaded only when a trusted interactive theme with `ui:script` is enabled.

import {
  UI_API_VERSION, UI_CONTRACT_FEATURES, UI_CONTRACT_LAYERS, UI_CONTRACT_PARTS, UI_CONTRACT_SDK_EVENTS, UI_CONTRACT_SLOTS,
  type UIContractLayer, type UIContractPart, type UIContractSDKEvent, type UIContractSlot,
} from '../styles/ui-contract'
import { hideWailsGlobals } from '../wails'

export interface UIStateSnapshot {
  appearance: 'light' | 'dark'
  motion: 'full' | 'reduced'
  locale: string
  dir: 'ltr' | 'rtl'
  view: string
  vmName: string
  vmState: string
  busy: boolean
  hasError: boolean
  sidebarCollapsed: boolean
  safeMode: boolean
  vms: Array<{ name: string; state: string }>
}

export interface ThemeSDKHostActions {
  toggleSidebar: () => void
  openSettings: () => void
  focusVMWindow: (name: string) => void
}

interface ReimsUISDK {
  readonly uiApi: string
  /** Stable host features (e.g. `slot.sidebar.footer`); feature-detect instead of comparing versions. */
  readonly features: readonly string[]
  /** Registers a cleanup callback run in LIFO order on theme switch/disable. */
  onDispose: (fn: () => void) => void
  /** Runs a named feature isolated so errors disable only that feature. */
  feature: (name: string, setup: (dispose: (fn: () => void) => void) => void) => void
  /** Read-only non-sensitive state snapshot & subscription. */
  getState: () => UIStateSnapshot
  subscribeState: (cb: (snap: UIStateSnapshot) => void) => () => void
  /** Queries elements strictly by contract part class (`rg-p-*`). */
  queryPart: (part: UIContractPart) => HTMLElement | null
  /** All elements of a repeated part (e.g. `rg-p-nav-item`), in document order. */
  queryParts: (part: UIContractPart) => HTMLElement[]
  /** Shared MutationObserver bus scoped to a contract part. */
  observePart: (part: UIContractPart, cb: () => void) => () => void
  /** Shared RAF read/write batch pipeline to avoid layout thrashing. */
  scheduleRead: (fn: () => void) => void
  scheduleWrite: (fn: () => void) => void
  /**
   * Framework-agnostic DOM mounting into a declared slot anchor. Repeated slots
   * (`nav.item.trailing`) take the item key from `slotKeys`.
   */
  mountSlot: (slot: UIContractSlot, node: HTMLElement, key?: string) => () => void
  /** Keys of the currently rendered instances of a repeated slot (VM references). */
  slotKeys: (slot: UIContractSlot) => string[]
  /** Mounts into a full-window layer (`layer.background` / `layer.overlay`). */
  mountLayer: (layer: UIContractLayer, node: HTMLElement) => () => void
  /** Subscribes to a host event (VM state, tasks, toasts, view changes). */
  on: (event: UIContractSDKEvent, cb: (data: unknown) => void) => () => void
  /** Restricted non-destructive UI actions only (no start/stop/delete/config write). */
  actions: ThemeSDKHostActions
}

const stateListeners = new Set<(snap: UIStateSnapshot) => void>()
const eventListeners = new Map<string, Set<(data: unknown) => void>>()

/** Delivers a host event to subscribed theme handlers (themeEngine.emitThemeEvent). */
export function emitThemeSDKEvent(event: string, data: unknown): void {
  const set = eventListeners.get(event)
  if (!set) return
  for (const cb of set) {
    try { cb(data) } catch (e) { console.warn('[uiSdk] event listener failed:', event, e) }
  }
}

export function notifyThemeSDKState(snap: UIStateSnapshot): void {
  if (stateListeners.size === 0) return
  for (const cb of stateListeners) {
    try { cb(snap) } catch (e) { console.warn('[uiSdk] state listener failed:', e) }
  }
}

// Shared RAF read/write pipeline.
let readQueue: Array<() => void> = []
let writeQueue: Array<() => void> = []
let rafScheduled = false

function flushFrame() {
  rafScheduled = false
  const reads = readQueue
  const writes = writeQueue
  readQueue = []
  writeQueue = []
  for (const r of reads) { try { r() } catch (e) { console.warn('[uiSdk] scheduled read failed:', e) } }
  for (const w of writes) { try { w() } catch (e) { console.warn('[uiSdk] scheduled write failed:', e) } }
}

function scheduleRAF() {
  if (rafScheduled) return
  rafScheduled = true
  requestAnimationFrame(flushFrame)
}

export async function mountInteractiveThemeScript(
  scriptURL: string,
  getState: () => UIStateSnapshot,
  actions: ThemeSDKHostActions,
): Promise<() => void> {
  if (!scriptURL.startsWith('/plugin-assets/') || scriptURL.includes('..')) {
    throw new Error('Refused to load theme script outside /plugin-assets/')
  }
  let disposed = false
  const disposers = new Set<() => void>()
  const partSet = new Set<string>(UI_CONTRACT_PARTS)
  const slotSet = new Set<string>(UI_CONTRACT_SLOTS)
  const layerSet = new Set<string>(UI_CONTRACT_LAYERS)
  const eventSet = new Set<string>(UI_CONTRACT_SDK_EVENTS)

  const addDisposer = (fn: () => void) => {
    if (disposed) return
    disposers.add(fn)
  }

  const mountInto = (host: HTMLElement | null, node: HTMLElement) => {
    if (disposed || !host) return () => {}
    host.appendChild(node)
    const off = () => {
      node.remove()
      disposers.delete(off)
    }
    addDisposer(off)
    return off
  }

  const disposeAll = () => {
    if (disposed) return
    disposed = true
    const list = Array.from(disposers).reverse()
    disposers.clear()
    for (const fn of list) {
      try { fn() } catch (e) { console.warn('[uiSdk] disposer failed:', e) }
    }
  }

  const sdk: ReimsUISDK = {
    uiApi: UI_API_VERSION,
    features: UI_CONTRACT_FEATURES,
    onDispose: addDisposer,
    feature: (_name, setup) => {
      if (disposed) return
      const localDisposers: Array<() => void> = []
      const localDispose = () => {
        while (localDisposers.length > 0) {
          try { localDisposers.pop()?.() } catch (e) { console.warn('[uiSdk] feature disposer failed:', e) }
        }
      }
      addDisposer(localDispose)
      try {
        setup((fn) => localDisposers.push(fn))
      } catch (e) {
        // Feature-isolated error: tear down only this feature.
        console.warn('[uiSdk] feature setup failed:', _name, e)
        localDispose()
      }
    },
    getState: () => {
      const s = getState()
      return { ...s, vms: s.vms.map((v) => ({ ...v })) }
    },
    subscribeState: (cb) => {
      if (disposed) return () => {}
      stateListeners.add(cb)
      const off = () => {
        stateListeners.delete(cb)
        disposers.delete(off)
      }
      addDisposer(off)
      return off
    },
    queryPart: (part) => {
      if (disposed || !partSet.has(part)) return null
      return document.querySelector<HTMLElement>(`.${part}`)
    },
    queryParts: (part) => {
      if (disposed || !partSet.has(part)) return []
      return Array.from(document.querySelectorAll<HTMLElement>(`.${part}`))
    },
    observePart: (part, cb) => {
      if (disposed || !partSet.has(part)) return () => {}
      const target = document.querySelector<HTMLElement>(`.${part}`)
      if (!target) return () => {}
      const obs = new MutationObserver(() => {
        if (disposed) return
        try { cb() } catch (e) { console.warn('[uiSdk] part observer failed:', part, e) }
      })
      obs.observe(target, { attributes: true, childList: true, subtree: false })
      const off = () => {
        obs.disconnect()
        disposers.delete(off)
      }
      addDisposer(off)
      return off
    },
    scheduleRead: (fn) => {
      if (disposed) return
      readQueue.push(() => { if (!disposed) fn() })
      scheduleRAF()
    },
    scheduleWrite: (fn) => {
      if (disposed) return
      writeQueue.push(() => { if (!disposed) fn() })
      scheduleRAF()
    },
    mountSlot: (slot, node, key) => {
      if (!slotSet.has(slot)) return () => {}
      const sel = `[data-rg-slot="${CSS.escape(slot)}"]` + (key ? `[data-rg-key="${CSS.escape(key)}"]` : '')
      return mountInto(document.querySelector<HTMLElement>(sel), node)
    },
    slotKeys: (slot) => {
      if (disposed || !slotSet.has(slot)) return []
      return Array.from(document.querySelectorAll<HTMLElement>(`[data-rg-slot="${CSS.escape(slot)}"][data-rg-key]`))
        .map((el) => el.dataset.rgKey ?? '')
        .filter(Boolean)
    },
    mountLayer: (layer, node) => {
      if (!layerSet.has(layer)) return () => {}
      return mountInto(document.querySelector<HTMLElement>(`[data-rg-layer="${CSS.escape(layer)}"]`), node)
    },
    on: (event, cb) => {
      if (disposed || !eventSet.has(event)) return () => {}
      let set = eventListeners.get(event)
      if (!set) {
        set = new Set()
        eventListeners.set(event, set)
      }
      set.add(cb)
      const off = () => {
        eventListeners.get(event)?.delete(cb)
        disposers.delete(off)
      }
      addDisposer(off)
      return off
    },
    actions: {
      toggleSidebar: actions.toggleSidebar,
      openSettings: actions.openSettings,
      focusVMWindow: actions.focusVMWindow,
    },
  }

  // Hide Wails binding globals from `window` before executing any theme script,
  // and shadow bridge identifiers inside its closure. Scripts in the main
  // window still share the DOM realm, so `ui:script` requires explicit approval.
  hideWailsGlobals()

  const resp = await fetch(scriptURL, { credentials: 'same-origin' })
  if (!resp.ok) throw new Error(`Failed to fetch theme script (${resp.status})`)
  const source = await resp.text()
  const runner = new Function('sdk', 'go', 'runtime', 'WailsInvoke', 'wails', `"use strict";\n${source}`)
  try {
    runner(sdk, undefined, undefined, undefined, undefined)
  } catch (err) {
    disposeAll()
    throw err
  }
  return disposeAll
}
