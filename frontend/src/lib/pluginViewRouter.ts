type PluginViewLocation = 'sidebar' | 'vm.tab' | 'settings' | 'dialog'

export interface PluginViewRoute {
  pluginId: string
  viewId: string
  location: PluginViewLocation
  vm?: string
  /** Host page that was selected when this view opened; closing the view restores it. */
  from?: string
}

export interface PluginViewState {
  route: PluginViewRoute | null
  dialogs: PluginViewRoute[]
  returnStack: PluginViewRoute[]
}

export const emptyPluginViewState: PluginViewState = { route: null, dialogs: [], returnStack: [] }

export function pluginViewKey(route: Pick<PluginViewRoute, 'pluginId' | 'viewId'>): string {
  return `${route.pluginId}/${route.viewId}`
}

function sameRoute(a: PluginViewRoute | null, b: PluginViewRoute): boolean {
  return !!a && pluginViewKey(a) === pluginViewKey(b) && a.location === b.location && (a.vm ?? '') === (b.vm ?? '')
}

/** Evaluates a view's `when`, e.g. "vmState==running" (same syntax as theme decoration states). */
export function matchViewCondition(when: string | undefined, values: Record<string, string>): boolean {
  const expr = (when ?? '').trim()
  if (!expr || expr === 'default') return true
  const [key, value] = expr.split('==').map((part) => part.trim())
  return value !== undefined && values[key] === value
}

export function openPluginView(state: PluginViewState, target: PluginViewRoute): PluginViewState {
  if (target.location === 'dialog') {
    // Reopening a dialog returns to it by closing the ones stacked above it.
    const open = state.dialogs.findIndex((item) => sameRoute(item, target))
    return { ...state, dialogs: open >= 0 ? state.dialogs.slice(0, open + 1) : [...state.dialogs, target] }
  }
  if (sameRoute(state.route, target)) return { ...state, dialogs: [] }
  const returnStack = state.route ? [...state.returnStack, state.route].slice(-16) : state.returnStack
  return { route: target, dialogs: [], returnStack }
}

/** Closes the top dialog or the current view; `page` is the host page to select again. */
export function closePluginView(state: PluginViewState): { state: PluginViewState; closed: boolean; page?: string } {
  if (state.dialogs.length > 0) {
    return { state: { ...state, dialogs: state.dialogs.slice(0, -1) }, closed: true }
  }
  if (!state.route) return { state, closed: false }
  // A VM tab always closes to that VM's overview, which ends the history.
  if (state.route.location === 'vm.tab') return { state: emptyPluginViewState, closed: true }
  const returnStack = [...state.returnStack]
  const route = returnStack.pop() ?? null
  return { state: { route, dialogs: [], returnStack }, closed: true, page: state.route.from }
}

export function closePluginDialog(state: PluginViewState, target: PluginViewRoute): PluginViewState {
  return { ...state, dialogs: state.dialogs.filter((route) => !sameRoute(route, target)) }
}

export function prunePluginViews(
  state: PluginViewState,
  validViews: ReadonlySet<string>,
  validVM: (vm: string | undefined) => boolean,
  available: (route: PluginViewRoute) => boolean = () => true,
): PluginViewState {
  const valid = (route: PluginViewRoute) => validViews.has(pluginViewKey(route)) && (!route.vm || validVM(route.vm))
  const usable = (route: PluginViewRoute) => valid(route) && available(route)
  const route = state.route && usable(state.route) ? state.route : null
  return {
    route,
    dialogs: state.dialogs.filter(valid),
    returnStack: route ? state.returnStack.filter(usable) : [],
  }
}
