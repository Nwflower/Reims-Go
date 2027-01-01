import React, { Suspense, lazy, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { AppDialogs } from './components/AppDialogs'
import { AppMainView } from './components/AppMainView'
import { CommandPalette } from './components/CommandPalette'
import { DataRootReadOnly } from './components/DataRootReadOnly'
import { DiagnosticsExportDialog } from './components/DiagnosticsExportDialog'
import { GuestArt, hasGuestArt } from './components/GuestIcon'
import { CustomVMIconsBadge } from './components/IconCustomizerPopover'
import { LogPanel } from './components/LogPanel'
import {
  ABOUT_ID, HOST_ID, INSTALLERS_ID, OVERVIEW_ID, PAGE_IDS, PLUGINS_ID, SETTINGS_ID, Sidebar, TROUBLESHOOT_ID,
} from './components/Sidebar'
import { Titlebar } from './components/Titlebar'
import { UpdateCapsule } from './components/UpdateCapsule'
import { ApplicationMenu } from './macos/ApplicationMenu'
import { macOSMajor } from './macos/macosRelease'
import { OnlineRecoveryDialog } from './macos/OnlineRecoveryDialog'
import { VersionArt } from './macos/VersionArt'
import { buildFallbackChain, I18nKey, localeDir, parseAppError, resolveActiveLocale, setPluginLocales, t } from './i18n'
import { AppContext } from './lib/appContext'
import { hasVisibleDialog } from './lib/dialogState'
import { editableDriverSettings } from './lib/driverSettings'
import { guestFamilyOf, hasStambhaRuntime, isMacOSDriver, liveVMInfo, resolveVMLogMode, vmFeatures } from './lib/endpoints'
import { resolveFullscreenHotkey } from './lib/fullscreenHotkey'
import { needsRuntimeSetup } from './lib/guestDrivers'
import { hostCapabilities, hostIsReady, needsPortableRuntime } from './lib/hostCapabilities'
import { hasFyRunMacOSRuntime, hasRuntimeCapability, isFyRunMacOSActive } from './lib/runtimeStatus'
import { isShortcut } from './lib/shortcuts'
import { countHostAdvice } from './lib/hostAdvice'
import { pluginViewKey, type PluginViewRoute } from './lib/pluginViewRouter'
import { creatingVMTasks } from './lib/tasks'
import { applyActiveLocaleFonts, applyActiveTheme, disposeActiveThemeAndLocaleFonts, notifyInteractiveThemeState } from './lib/themeEngine'
import type { TitleMenuProps } from './lib/titleMenu'
import type { UIStateSnapshot } from './lib/uiSdk'
import { useAppearance } from './lib/useAppearance'
import { useUpdateChannel } from './lib/useUpdateChannel'
import { useAppUpdate } from './lib/useAppUpdate'
import { useCreateVMFlow } from './lib/useCreateVMFlow'
import { useDriverDetails } from './lib/useDriverDetails'
import { useFileDrop } from './lib/useFileDrop'
import { useHostStreams } from './lib/useHostStreams'
import { coalesceRefresh } from './lib/stateRefresh'
import { usePluginViews } from './lib/usePluginViews'
import { useThemeEvents } from './lib/useThemeEvents'
import { useVMActions } from './lib/useVMActions'
import { useVMBusy } from './lib/useVMBusy'
import { readVMIconPrefs, type VMIconChoice, type VMIconsMap, writeVMIconPrefs } from './lib/vmIconPrefs'
import { vmRefKey } from './lib/vmRef'
import { AppState, Locale, Task, VMDetail, VMListItem, ViewContribution } from './types'
import { TooltipProvider } from './ui/controls'
import { ThemeDecorations, ThemeVisualsProvider } from './ui/themeVisuals'
import { Toaster, type ToastInput, useToasts } from './ui/toast'
import { api, DROP_NETWORK_VOLUMES_DENIED, events, WindowMinimise, WindowToggleMaximise } from './wails'

const Setup = lazy(() => import('./components/Setup').then((m) => ({ default: m.Setup })))
const InstallersPage = lazy(() => import('./macos/InstallersPage').then((m) => ({ default: m.InstallersPage })))
const PluginViewHost = lazy(() => import('./components/PluginViewHost').then((m) => ({ default: m.PluginViewHost })))

const titleMenuPages = { installers: INSTALLERS_ID, plugins: PLUGINS_ID, host: HOST_ID, settings: SETTINGS_ID, about: ABOUT_ID }
const errText = (e: unknown) => parseAppError(e).summary

type HostDropAck = { status: string; error?: string }

export function showHostDropAck(
  ack: HostDropAck,
  locale: Locale,
  pushToast: (toast: ToastInput) => void,
  fail: (title: string, error: string) => void,
) {
  if (ack.status !== 'failed') return
  if (ack.error === DROP_NETWORK_VOLUMES_DENIED) {
    pushToast({ kind: 'error', title: t(locale, 'gtDropAccessLimited'), description: t(locale, 'gtDropAccessHint') })
    return
  }
  fail(t(locale, 'failDrop'), ack.error || '')
}

export function vmListMetadata(vms: readonly VMListItem[]) {
  const displayNames: Record<string, string> = Object.create(null)
  const macosMajors: Record<string, number | null> = Object.create(null)
  for (const vm of vms) {
    const key = vmRefKey(vm)
    displayNames[key] = vm.note?.trim() ?? ''
    macosMajors[key] = isMacOSDriver(vm.driver_id) ? macOSMajor(vm.macos_version, vm.name, displayNames[key]) : null
  }
  return { displayNames, macosMajors }
}

export const App: React.FC = () => {
  const [state, setState] = useState<AppState | null>(null)
  const [nativeMenuReady, setNativeMenuReady] = useState(false)
  const [selected, setSelectedPage] = useState<string>(OVERVIEW_ID)
  const [cmdPaletteOpen, setCmdPaletteOpen] = useState(false)
  const [vmIcons, setVMIcons] = useState<VMIconsMap>(() => readVMIconPrefs())
  const updateVMIcon = useCallback((refKey: string, choice: VMIconChoice | undefined) => {
    setVMIcons((prev) => {
      const next = { ...prev }
      if (choice) next[refKey] = choice
      else delete next[refKey]
      return next
    })
  }, [])
  const [detail, setDetail] = useState<VMDetail | null>(null)
  const [detailStale, setDetailStale] = useState(false)
  const setFreshDetail = useCallback((d: VMDetail | null) => { setDetail(d); setDetailStale(false) }, [])
  const [detailRevision, setDetailRevision] = useState(0)
  const vmBusy = useVMBusy()
  const [loadError, setLoadError] = useState('')
  const [setupStage, setSetupStage] = useState<'folder' | 'runtime' | null>(null)

  const [sidebarOpen, setSidebarOpen] = useState<boolean>(() => {
    try { return localStorage.getItem('reims-go-sidebar') !== 'hidden' } catch (e) { console.warn('[app] read sidebar state failed:', e); return true }
  })
  const toggleSidebar = () => setSidebarOpen((open) => !open)
  const persistedPrefs = useRef({ sidebarOpen, vmIcons })
  useEffect(() => {
    if (persistedPrefs.current.vmIcons !== vmIcons) writeVMIconPrefs(vmIcons)
    if (persistedPrefs.current.sidebarOpen !== sidebarOpen) {
      try { localStorage.setItem('reims-go-sidebar', sidebarOpen ? 'shown' : 'hidden') } catch (e) { console.warn('[app] persist sidebar state failed:', e) }
    }
    persistedPrefs.current = { sidebarOpen, vmIcons }
  }, [sidebarOpen, vmIcons])

  const toasts = useToasts()
  const pushToast = toasts.push
  const creatingNamesRef = useRef<Set<string>>(new Set())
  const pendingSetupAdvanceRef = useRef(false)
  const setupDismissedRef = useRef(false)
  const pendingDetailReloadRef = useRef(false)
  const failGenericLabelRef = useRef('')
  const portableRuntimeRef = useRef(false)

  const refresh = useMemo(() => coalesceRefresh<AppState | null>(async (reloadDetail, cancelled, whenLatest) => {
    const advanceSetup = pendingSetupAdvanceRef.current
    if (reloadDetail) pendingDetailReloadRef.current = true
    try {
      const s = await api.GetState()
      if (cancelled()) return null
      setState(s)
      setLoadError('')
      // A queued mutation may have selected a VM absent from this older list.
      whenLatest(() => {
        setSelectedPage((cur) => {
          if (PAGE_IDS.includes(cur)) return cur
          if ((s.vms ?? []).some((v) => vmRefKey(v) === cur || v.name === cur)) return cur
          if (creatingNamesRef.current.has(cur)) return cur
          return OVERVIEW_ID
        })
        if (s.needs_setup) setupDismissedRef.current = false
        if (advanceSetup && pendingSetupAdvanceRef.current) {
          pendingSetupAdvanceRef.current = false
          if (!setupDismissedRef.current) {
        setSetupStage(needsRuntimeSetup(s.host, !!s.active_runtime || hasFyRunMacOSRuntime(s.runtimes, s.fyrun) || hasStambhaRuntime(s.runtimes)) ? 'runtime' : null)
      }
        }
      })
      if (pendingDetailReloadRef.current) { pendingDetailReloadRef.current = false; setDetailRevision((r) => r + 1) }
      return s
    } catch (e) {
      if (cancelled()) return null
      setLoadError(errText(e))
      whenLatest(() => {
        if (!advanceSetup || !pendingSetupAdvanceRef.current) return
        pendingSetupAdvanceRef.current = false
        console.warn('[app] GetState after setup failed:', e)
        failRef.current(failGenericLabelRef.current, e)
        if (!setupDismissedRef.current) setSetupStage(portableRuntimeRef.current ? 'runtime' : null)
      })
      return null
    }
  }), [])

  // First paint only: any complete state, before or after, wins.
  useEffect(() => {
    api.GetStartupState()
      .then((s) => setState((cur) => cur ?? s))
      .catch((e) => console.warn('[app] GetStartupState failed:', e))
  }, [])

  const vms = useMemo(() => state?.vms ?? [], [state?.vms])
  const vmsRef = useRef(vms)
  const findVM = useCallback(
    (ref: string | null | undefined) => (ref ? vms.find((v) => vmRefKey(v) === ref) ?? vms.find((v) => v.name === ref) : undefined),
    [vms],
  )
  const selectedVM = !PAGE_IDS.includes(selected) ? findVM(selected) : undefined
  const driverAvailable = selectedVM?.state !== 'driver_unavailable'
  const selectedIsMacOS = !!selectedVM && driverAvailable && isMacOSDriver(selectedVM.driver_id)
  const selectedTransition = state?.transitions[selectedVM ? vmRefKey(selectedVM) : '']
  const effectiveState = selectedVM ? (state?.transitions[vmRefKey(selectedVM)] ?? selectedVM.state) : ''
  const { vmInfo, driverSettings: editable, activeSettings, setEditing, logMode } = useDriverDetails(!driverAvailable || selectedIsMacOS ? undefined : selectedVM, effectiveState, detailRevision)
  const fyrunMacOSReady = hasFyRunMacOSRuntime(state?.runtimes, state?.fyrun)
  const fyrunMacOSActive = isFyRunMacOSActive(state?.runtimes, state?.active_runtime, state?.fyrun)
  const vmLogMode = resolveVMLogMode({ selectedVM, selectedIsMacOS, driverLogMode: logMode, fyrunMacOSActive })
  const pending = selectedVM ? (state?.pending_changes[vmRefKey(selectedVM)] ?? []) : []

  // Plugin views consume the locale and theme they help resolve. Publish their
  // inputs together with the installed translations before the next paint.
  const [{ pluginUI, activeThemePayload }, setPresentation] = useState<
    Pick<ReturnType<typeof usePluginViews>, 'pluginUI' | 'activeThemePayload'>
  >({ pluginUI: null, activeThemePayload: null })
  const locale = useMemo(() => resolveActiveLocale(
    state?.config.locale, pluginUI?.locales ?? [], state?.detected_locale,
  ), [state?.config.locale, state?.detected_locale, pluginUI?.locales])
  const themeAppearanceCap = useMemo(() => {
    if (!pluginUI) return 'both'
    const active = activeThemePayload?.theme
      ?? pluginUI.themes?.find((th) => th.id === (activeThemePayload?.theme_id || 'builtin.theme.default'))
    if (!active) return 'light'
    return active.appearance === 'light' || active.appearance === 'dark' ? active.appearance : 'both'
  }, [pluginUI, activeThemePayload])
  const appearance = useAppearance(themeAppearanceCap)
  const { theme, themeMode, canLight, canDark, setThemeMode, reducedMotion } = appearance
  const dir = localeDir(locale)
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)

  const failRef = useRef<(title: string, error: unknown) => void>(() => {})
  const pv = usePluginViews({
    state, vms, selected, selectedVM, theme, locale,
    pageIDs: PAGE_IDS, settingsPageID: SETTINGS_ID, setSelectedPage, findVM,
    onOpenError: (error) => failRef.current(tr('open'), error),
  })
  const { bumpThemeRevision, resetViews } = pv
  const setSelected = useCallback((id: string) => { resetViews(); setSelectedPage(id) }, [resetViews])
  useLayoutEffect(() => {
    setPluginLocales(pv.pluginUI?.locales)
    return () => setPluginLocales(undefined)
  }, [pv.pluginUI?.locales])
  useLayoutEffect(() => {
    if (pluginUI !== pv.pluginUI || activeThemePayload !== pv.activeThemePayload) {
      setPresentation({ pluginUI: pv.pluginUI, activeThemePayload: pv.activeThemePayload })
    }
  }, [pv.pluginUI, pv.activeThemePayload, pluginUI, activeThemePayload])

  const streams = useHostStreams({
    locale, selectedVM, vmLogMode, refresh, bumpThemeRevision, pushToast,
    onHostDropAck: (ack) => showHostDropAck(ack, locale, pushToast, (title, err) => failRef.current(title, err)),
  })
  const fail = streams.fail
  const tasks = streams.tasks

  useEffect(() => {
    if (!selectedVM || !selectedIsMacOS) { setDetail(null); setDetailStale(false); return }
    if (detail?.name !== selectedVM.name) { setDetail(null); setDetailStale(false) }
    let live = true
    api.GetVMDetail(selectedVM.name)
      .then((d) => { if (live) { setDetail(d); setDetailStale(false) } })
      .catch((e) => {
        console.warn('[app] GetVMDetail failed:', selectedVM.name, e)
        if (live) { setDetail((prev) => (prev?.name === selectedVM.name ? prev : null)); setDetailStale(true) }
      })
    return () => { live = false }
  }, [selectedVM?.name, selectedVM?.driver_id, selectedVM?.state, selectedTransition, selectedIsMacOS, detailRevision, state?.active_runtime?.commit, state?.runtime_capture_supported])

  const matchedDetail = detail && selectedVM && selectedIsMacOS && detail.name === selectedVM.name ? detail : null
  const freshDetail = !detailStale ? matchedDetail : null
  const selectedFeatures = vmFeatures(vmInfo ?? selectedVM, state?.host)
  const driverSettings = editable
  const settingsReady = !!freshDetail || !!driverSettings
  const fixedModeSupported = hasRuntimeCapability(state?.active_runtime, 'display-fixed-mode')
  const diskCacheSupported = hasRuntimeCapability(state?.active_runtime, 'win32-native-aio')
  const aspectLockSupported = hasRuntimeCapability(state?.active_runtime, 'window-aspect-lock')
  const stambhaAvailable = hasStambhaRuntime(state?.runtimes)
  const caps = hostCapabilities(state?.host)
  const nativeTitlebar = caps.native_title_bar
  const nativeMenu = caps.native_menu
  const hostReady = hostIsReady(caps, !!state?.active_runtime || fyrunMacOSReady || stambhaAvailable)
  const canSuspend = state?.can_suspend ?? false
  const canSuspendVM = (vm: VMListItem | undefined) => {
    const f = vmFeatures(vm)
    return f.macos ? canSuspend : f.suspend
  }
  const fullscreenHotkey = caps.fullscreen_hotkey && state?.config.fullscreen_hotkey_enabled ? resolveFullscreenHotkey(state.config.fullscreen_hotkey) : undefined
  const showSetup = !!state && (state.needs_setup || (needsPortableRuntime(caps) && setupStage === 'runtime'))
  const showReadOnly = !!state && !showSetup && !!state.data_root_status?.read_only

  const actions = useVMActions({
    state, vms, selected, selectedVM, selectedFeatures, locale, hostPageID: HOST_ID, showReadOnly, vmBusy,
    canSuspendVM, findVM, setSelected, setDetail: setFreshDetail,
    openDriverSettings: (vm) => {
      const id = vm.driver_id ?? ''
      if (!id) return
      void Promise.all([
        api.GetVMInfo(id, vm.name).catch((e) => { console.warn('[settings] GetVMInfo failed:', e); return null }),
        api.ListDrivers().catch((e) => { console.warn('[settings] ListDrivers failed:', e); return [] }),
      ]).then(([info, list]) => {
        const merged = liveVMInfo(vm, info)
        const drv = list?.find((d) => d.id === id)
        const s = editableDriverSettings(merged, drv)
        if (s) setEditing(s)
      })
    },
    refresh, pushToast, fail,
  })
  const wizard = useCreateVMFlow({
    state, locale, selected, hostPageID: HOST_ID, stambhaAvailable, fixedModeSupported,
    setSelected, openVMSettings: actions.openVMSettings,
    onTrackPendingCreate: (name) => { creatingNamesRef.current.add(name) },
    refresh, pushToast, fail,
  })

  const existingVMNames = useMemo(() => new Set(vms.map((v) => v.name)), [vms])
  const creatingItems = useMemo<{ name: string; task?: Task }[]>(() => {
    const creating = creatingVMTasks(streams.creates, existingVMNames)
    const names = new Set(creating.map((t) => t.subject))
    return [
      ...creating.map((task) => ({ name: task.subject, task })),
      ...wizard.pendingCreates.filter((name) => !existingVMNames.has(name) && !names.has(name)).map((name) => ({ name })),
    ]
  }, [streams.creates, existingVMNames, wizard.pendingCreates])
  const vmStates = useMemo(() => vms.map((v) => ({ name: v.name, state: state?.transitions[vmRefKey(v)] ?? v.state })), [vms, state?.transitions])
  const runningVMCount = useMemo(() => vmStates.filter((v) => v.state === 'running').length, [vmStates])
  const selectedCreating = !selectedVM && !PAGE_IDS.includes(selected) ? creatingItems.find((item) => item.name === selected) : undefined

  const { displayNames, macosMajors } = useMemo(() => vmListMetadata(vms), [vms])
  const displayNameSaved = (refKey: string, note: string) => {
    setState((prev) => prev?.vms ? {
      ...prev, vms: prev.vms.map((vm) => vmRefKey(vm) === refKey ? { ...vm, note } : vm),
    } : prev)
  }

  useEffect(() => {
    const html = document.documentElement
    html.lang = locale === 'en-XA' ? 'en' : locale
    html.dir = dir
    html.dataset.locale = locale
    const chain = buildFallbackChain(locale, pluginUI?.locales)
    const fontPack = chain.map((step) => pluginUI?.locales?.find((p) => p.locale === step)).find((p) => p?.fonts && p.fonts.length > 0)
    applyActiveLocaleFonts(fontPack?.fonts)
  }, [locale, dir, pluginUI?.locales])
  useEffect(() => () => { disposeActiveThemeAndLocaleFonts() }, [])

  const update = useAppUpdate({ channel: state?.config.app_update_channel, mode: state ? caps.update : 'unavailable', updates: streams.updates, runningVMCount, onError: (e) => fail(tr('updateFailed'), e) })
  const channel = useUpdateChannel(state, setState, refresh, update.recheck)

  useEffect(() => {
    const v = state?.app_version
    if (!v || pluginUI === null) return
    try {
      const last = localStorage.getItem('reims-go-last-version')
      if (last && last !== v) pushToast({ kind: 'ok', title: tr('updateDoneToast', { v }) })
      localStorage.setItem('reims-go-last-version', v)
    } catch (e) { console.warn('[app] track last app version failed:', e) }
  }, [state?.app_version, pluginUI !== null])

  const installRuntime = (commit: string) => { api.InstallRuntimeOnline(commit).catch((e) => fail(tr('failRuntime'), e)) }
  const setChannel = (alpha: boolean) => { api.SetRuntimeChannel(alpha ? 'alpha' : 'stable').then(() => refresh()).catch((e) => fail(tr('failGeneric'), e)) }
  const cancelTask = (id: string) => { api.CancelTask(id).catch((e) => fail(tr('failGeneric'), e)) }
  const importRuntime = async () => {
    try {
      const file = await api.PickFile(tr('importRuntime'), '*.tar.zst;*.zip')
      if (!file) return
      await api.InstallRuntimeArchive(file)
      await refresh()
    } catch (e) {
      if (parseAppError(e).code === 'E_RUNTIME_ACTIVATION') await refresh()
      fail(tr('failRuntime'), e)
    }
  }
  const folderDone = async () => {
    if (!setupDismissedRef.current) pendingSetupAdvanceRef.current = true
    await refresh()
  }

  const currentView = showSetup ? 'setup' : pv.activePluginRoute?.location === 'sidebar' ? 'plugins' : pv.activePluginRoute?.location === 'settings' ? 'settings' : pv.activePluginRoute?.location === 'vm.tab' ? 'vm' : selected === HOST_ID ? 'host' : selected === INSTALLERS_ID ? 'installers' : selected === PLUGINS_ID ? 'plugins' : selected === SETTINGS_ID ? 'settings' : selected === ABOUT_ID ? 'about' : 'vm'
  const isBusyAny = Object.keys(vmBusy.busy).length > 0 || streams.runningTasks > 0
  const hasAnyError = streams.unseenErrors > 0 || !!loadError
  const uiStateSnap: UIStateSnapshot = {
    appearance: theme, motion: reducedMotion ? 'reduced' : 'full', locale, dir, view: currentView,
    vmName: selectedVM?.name ?? '', vmState: effectiveState, busy: isBusyAny, hasError: hasAnyError,
    sidebarCollapsed: !sidebarOpen, safeMode: !!state?.safe_mode,
    vms: vmStates,
  }
  const uiStateRef = useRef<UIStateSnapshot>(uiStateSnap)
  useLayoutEffect(() => {
    uiStateRef.current = uiStateSnap
    vmsRef.current = vms
    failRef.current = fail
    failGenericLabelRef.current = tr('failGeneric')
    portableRuntimeRef.current = needsPortableRuntime(caps)
    creatingNamesRef.current = new Set(creatingItems.map((item) => item.name))
  })
  useEffect(() => {
    const el = document.documentElement
    el.dataset.view = currentView
    el.dataset.vmState = effectiveState || 'none'
    el.dataset.busy = String(isBusyAny)
    el.dataset.hasError = String(hasAnyError)
    el.dataset.sidebarCollapsed = String(!sidebarOpen)
    el.dataset.safeMode = String(!!state?.safe_mode)
    notifyInteractiveThemeState(uiStateRef.current)
  }, [currentView, effectiveState, isBusyAny, hasAnyError, sidebarOpen, state?.safe_mode, locale, dir, theme, reducedMotion])

  useThemeEvents({ view: currentView, selectedVM: selectedVM ? vmRefKey(selectedVM) : '', vms, transitions: state?.transitions, tasks: streams.taskMap })
  useEffect(() => {
    void applyActiveTheme(activeThemePayload, theme, () => uiStateRef.current, {
      toggleSidebar,
      openSettings: () => setSelected(SETTINGS_ID),
      focusVMWindow: (vmName) => {
        const vm = vmsRef.current.find((v) => vmRefKey(v) === vmName) ?? vmsRef.current.find((v) => v.name === vmName)
        void api.FocusVMWindow(vm?.driver_id ?? '', vm?.name ?? vmName).catch((e) => console.warn('[theme] FocusVMWindow failed:', vmName, e))
      },
    })
  }, [activeThemePayload, theme])

  const copy = async (text: string) => {
    try { await navigator.clipboard.writeText(text); pushToast({ kind: 'ok', title: tr('toastCopied') }) }
    catch (e) { fail(tr('failGeneric'), e) }
  }
  const setLang = async (l: Locale) => { await api.SetLocale(l); void refresh() }

  const navigateHost = (target: { page?: string; vm?: string }) => {
    if (target.vm) {
      const vm = findVM(target.vm)
      if (!vm) throw new Error(`Unknown VM: ${target.vm}`)
      setSelected(vmRefKey(vm))
      return
    }
    const pages: Record<string, string> = { host: HOST_ID, images: INSTALLERS_ID, plugins: PLUGINS_ID, settings: SETTINGS_ID, about: ABOUT_ID }
    const page = pages[target.page ?? '']
    if (!page) throw new Error(`Unknown page: ${target.page}`)
    setSelected(page)
  }

  const renderPluginView = (route: PluginViewRoute, view: ViewContribution, dialog = false) => (
    <Suspense key={`${pluginViewKey(route)}:${route.vm ?? ''}:${dialog ? 'dialog' : 'page'}`} fallback={null}>
      <PluginViewHost
        view={view} locale={locale} appearance={theme} assetToken={pluginUI?.asset_token ?? ''}
        vm={route.vm} dialog={dialog} metadata={pv.pluginViewMeta[pluginViewKey(route)]}
        onMetadata={(metadata) => pv.updateViewMetadata(view, metadata)}
        onOpenView={pv.openView} onCloseView={dialog ? () => pv.closeDialog(route) : pv.closeView}
        onNavigate={navigateHost}
      />
    </Suspense>
  )

  const shortcutRef = useRef<(e: KeyboardEvent) => void>(() => {})
  const appDialogOpen = showSetup || showReadOnly || wizard.showWizard || actions.showSettings || activeSettings || cmdPaletteOpen || actions.affinityTarget || actions.deleteTarget ||
    actions.discardSuspendTarget || actions.sendTextTarget || actions.cloneSource || actions.onlineRecoveryTarget || actions.diagResult || update.confirming ||
    streams.closeDownloadsOpen || streams.elevationQueue.length > 0 || streams.confirmQueue.length > 0
  const handleShortcut = (e: KeyboardEvent) => {
    if (!state || !isShortcut(e, nativeMenu)) return
    const k = e.key.toLowerCase()
    if (k === 'k' && cmdPaletteOpen) { e.preventDefault(); setCmdPaletteOpen(false); return }
    if (appDialogOpen || hasVisibleDialog()) return
    if (k === 'k') { e.preventDefault(); setCmdPaletteOpen(true); return }
    if (k === 'n') { e.preventDefault(); void wizard.openWizard() }
    else if (k === ',' && !showSetup && !showReadOnly) { e.preventDefault(); setSelected(SETTINGS_ID) }
    else if (k === 'l') { e.preventDefault(); streams.toggleLogs() }
    else if (k === 'b' && !showSetup) { e.preventDefault(); toggleSidebar() }
    else if (k === 'enter' && selectedVM && !e.shiftKey) { e.preventDefault(); actions.primaryAction(vmRefKey(selectedVM)) }
  }
  useEffect(() => {
    const h = (e: KeyboardEvent) => shortcutRef.current(e)
    window.addEventListener('keydown', h)
    return () => window.removeEventListener('keydown', h)
  }, [])

  const openWizardRef = useRef(wizard.openWizard)
  useLayoutEffect(() => {
    shortcutRef.current = handleShortcut
    openWizardRef.current = wizard.openWizard
  })
  useEffect(() => {
    const offSelect = events.onTraySelectVM((name) => { setSelected(name) })
    const offNew = events.onTrayNewVM(() => { void openWizardRef.current() })
    const offDiscard = events.onTrayDiscardSuspend((name) => { setSelected(name); actions.setDiscardSuspendTarget(name) })
    return () => { offSelect(); offNew(); offDiscard() }
  }, [setSelected])

  const dropping = useFileDrop(!!selectedVM && !!matchedDetail && !matchedDetail.has_installer && !matchedDetail.recovery_mode, (paths) => {
    if (!selectedVM) return
    api.DeliverPathsToGuest(selectedVM.name, paths)
      .then((delivered) => {
        if (!delivered || delivered.length === 0) return
        pushToast({ kind: 'ok', title: delivered.length === 1 ? tr('toastFileDelivered', { name: delivered[0] }) : tr('toastFilesDelivered', { n: delivered.length }) })
      })
      .catch((e) => fail(tr('failGuestTools'), e))
  })

  // Keep the title bar usable, but don't paint fallback copy while waiting
  // for a configured language pack. Built-in locales can render immediately.
  const requestedLocale = state?.config.locale && state.config.locale !== 'auto'
    ? state.config.locale : state?.detected_locale || navigator.language
  const localePending = !loadError && (!state || (pluginUI === null && requestedLocale !== locale))
  const workspaceReady = !!state && !localePending && !showSetup && !showReadOnly
  const openVMSettings = () => {
    if (effectiveState === 'suspended') return
    if (driverSettings) { setEditing(driverSettings); return }
    if (freshDetail) { actions.setShowSettings(true); return }
    if (detailStale) { setDetailRevision((r) => r + 1); pushToast({ kind: 'error', title: tr('failGeneric') }) }
  }
  const titleMenuProps: TitleMenuProps = {
    locale, sidebarOpen, logsOpen: streams.logsOpen, themeMode, canLight, canDark, fullscreenHotkey,
    vm: selectedVM && driverAvailable ? {
      name: selectedVM.name, driver_id: selectedVM.driver_id, state: effectiveState,
      busy: vmRefKey(selectedVM) in vmBusy.busy, graphics: matchedDetail?.graphics,
      canSuspend: canSuspendVM(selectedVM), features: selectedFeatures, driverSettings: !!driverSettings,
    } : null,
    appVersion: state?.app_version, updateMode: caps.update,
    onToggleSidebar: toggleSidebar, onToggleLogs: streams.toggleLogs, onThemeMode: setThemeMode,
    onNewVM: wizard.openWizard, onVMAction: actions.onVMAction,
    onVMSettings: openVMSettings,
    onVMDelete: () => { if (selectedVM) actions.setDeleteTarget(vmRefKey(selectedVM)) },
    onNavigate: (page) => setSelected(titleMenuPages[page]),
    onOpenURL: (url) => { api.OpenURL(url).catch((e) => fail(tr('failGeneric'), e)) },
  }

  const hostAdviceCount = useMemo(() => countHostAdvice(state, hostReady), [state, hostReady])
  const isEmptyOverview = workspaceReady && selected === OVERVIEW_ID && vms.length === 0 && creatingItems.length === 0
  const sidebarSelected = pv.activePluginRoute?.location === 'sidebar' ? `__plugin_view__:${pluginViewKey(pv.activePluginRoute)}` : selected

  const renderVMIconNode = useCallback((vm: VMListItem, size: number) => {
    const key = vmRefKey(vm)
    const custom = vmIcons[key]
    if (custom) return <CustomVMIconsBadge choice={custom} size={size} />
    const family = guestFamilyOf(vm)
    if (hasGuestArt(family, vm.driver_id)) return <GuestArt family={family} shape="tile" />
    return <VersionArt shape="tile" major={macosMajors[key] ?? null} name={displayNames[key] || vm.name} />
  }, [vmIcons, macosMajors, displayNames])

  const renderVMScreenNode = useCallback((vm: VMListItem) => {
    const key = vmRefKey(vm)
    const family = guestFamilyOf(vm)
    if (hasGuestArt(family, vm.driver_id)) return <GuestArt family={family} shape="screen" className="vm-screen-art" />
    return <VersionArt shape="screen" className="vm-screen-art" major={macosMajors[key] ?? null} name={displayNames[key] || vm.name} />
  }, [macosMajors, displayNames])

  return (
    <ThemeVisualsProvider payload={activeThemePayload}>
    <AppContext.Provider value={{
      state, locale, appearance, selected, selectedVM, selectedIsMacOS, effectiveState,
      detail: matchedDetail, fixedModeSupported, fullscreenHotkey, displayNames, busyActions: vmBusy.busy,
      tasks, actions, wizard, streams, plugins: pv, update, channel,
      findVM, setSelected, navigateHost, renderPluginView, refresh, setLang, cancelTask,
      copy, pushToast, fail,
      typeText: (key, driverID, name, text) => { void actions.typeInto(key, () => api.TypeText(driverID, name, text)) },
    }}>
    <TooltipProvider>
      {nativeMenu && <ApplicationMenu props={titleMenuProps} onReady={setNativeMenuReady} state={{
        workspaceReady, dialogOpen: workspaceReady && (!!appDialogOpen || pv.pluginViewState.dialogs.length > 0),
        selectedVMKey: selectedVM && vmRefKey(selectedVM), vmSettingsReady: settingsReady,
      }} />}
      <div className="app-shell rg-p-shell">
        <div className="rg-layer rg-layer-background" data-rg-layer="layer.background" aria-hidden="true" />
        <Titlebar
          locale={locale} workspaceReady={workspaceReady} nativeTitlebar={nativeTitlebar}
          nativeMenuReady={nativeMenuReady} titleMenuProps={titleMenuProps}
          theme={theme} canLight={canLight} canDark={canDark}
          onThemeToggle={() => setThemeMode(theme === 'light' ? 'dark' : 'light')}
          onOpenCommandPalette={() => setCmdPaletteOpen(true)}
          onMinimize={() => WindowMinimise()} onToggleMaximize={() => WindowToggleMaximise()}
          onClose={() => api.RequestClose()}
        />

        {!localePending && state?.safe_mode && (
          <div className="safe-mode-banner" role="status">
            <span>{tr('safeModeBanner')}</span>
            <button type="button" className="link-btn" onClick={() => setSelected(PLUGINS_ID)}>{tr('safeModeManagePlugins')}</button>
          </div>
        )}

        {localePending ? (
          <main className="main rg-p-main" aria-busy="true"><span className="muted">…</span></main>
        ) : showSetup && state ? (
          <Suspense fallback={null}>
            <Setup
              locale={locale} locales={pluginUI?.locales} state={state}
              stage={state.needs_setup ? 'folder' : 'runtime'} runtimeTask={streams.runtimeTask}
              onLocale={setLang} onPluginsChanged={bumpThemeRevision} onFolderDone={folderDone}
              onFinish={() => { setupDismissedRef.current = true; pendingSetupAdvanceRef.current = false; setSetupStage(null) }} onError={fail} onChannel={setChannel}
              onInstallRuntime={installRuntime} onCancelTask={cancelTask} onImportRuntime={importRuntime}
            />
          </Suspense>
        ) : showReadOnly && state ? (
          <DataRootReadOnly locale={locale} status={state.data_root_status} message={state.data_root_message ?? ''} onChanged={() => { void refresh() }} onError={fail} />
        ) : (
          <div className={`workspace rg-p-workspace${sidebarOpen ? '' : ' sidebar-hidden'}`}>
            {sidebarOpen && <div className="sidebar-backdrop" aria-hidden="true" onClick={toggleSidebar} />}
            <Sidebar
              locale={locale} vms={vms} transitions={state?.transitions ?? {}} busyActions={vmBusy.busy}
              host={state?.host} selectedFeatures={selectedFeatures} selected={sidebarSelected} hostReady={hostReady} hostAdviceCount={hostAdviceCount} canSuspend={canSuspend}
              onSelect={(id) => {
                if (id.startsWith('__plugin_view__:')) {
                  const item = pv.sidebarPluginViews.find((entry) => entry.id === id)
                  if (item) pv.openViewFromClick(item.view)
                } else setSelected(id)
                if (sidebarOpen && window.matchMedia('(max-width: 768px)').matches) toggleSidebar()
              }}
              displayNames={displayNames} macosMajors={macosMajors} vmIcons={vmIcons}
              onActivate={actions.primaryAction} onNew={wizard.openWizard}
              onVMContextAction={actions.onSidebarContextAction}
              downloading={streams.downloading}
              safeMode={state?.safe_mode} updateDot={!!update.info?.has_update}
              pluginViews={pv.sidebarPluginViews} agentSessions={state?.agent_sessions}
              creatingVMs={creatingItems.map((item) => ({ name: item.name, percent: item.task?.percent ?? -1 }))}
              updateCard={update.shown ? (
                <UpdateCapsule
                  locale={locale} phase={update.installing ? 'ready' : update.phase}
                  latest={update.info?.latest ?? ''} task={update.task}
                  onOpen={() => setSelected(ABOUT_ID)} onDownload={update.download}
                  onCancel={() => { if (update.task) cancelTask(update.task.id) }}
                  onInstall={update.install} onDismiss={update.dismiss}
                />
              ) : null}
            />

            <AppMainView
              loadError={loadError} selectedCreating={selectedCreating}
              detailStale={detailStale} vmInfo={vmInfo} pending={pending}
              hostReady={hostReady} canSuspendVM={canSuspendVM}
              macosMajors={macosMajors} vmIcons={vmIcons}
              fullscreenHotkey={fullscreenHotkey} dropping={dropping}
              overviewHeroArt={<VersionArt shape="tile" major={26} name="macOS" />}
              renderVMIcon={renderVMIconNode} renderVMScreenArt={renderVMScreenNode}
              renderNativeInstallerSource={(nativeId, opts) => (
                nativeId === 'macos' && state ? (
                  <Suspense fallback={null}>
                    <InstallersPage
                      locale={locale} host={state.host} tasks={tasks}
                      refreshSignal={opts.refreshSignal} onBusyChange={opts.onBusyChange}
                      onCreateWithInstaller={wizard.openWizardWithInstaller}
                      onError={fail} onToast={(title) => pushToast({ kind: 'ok', title })}
                    />
                  </Suspense>
                ) : null
              )}
              onDisplayNameSaved={displayNameSaved} onVMIconChange={updateVMIcon}
              onOpenSettings={selectedIsMacOS || driverSettings ? openVMSettings : undefined}
              onRetryDetail={() => setDetailRevision((r) => r + 1)}
              onChannel={setChannel} onInstallRuntime={installRuntime} onImportRuntime={importRuntime}
            />
          </div>
        )}

        {!showSetup && (!isEmptyOverview || streams.logsOpen) && (
          <LogPanel
            resetRequest={streams.logResetRequest} locale={locale} open={streams.logsOpen} onToggle={streams.toggleLogs}
            tab={streams.logTab}
            onTab={streams.setLogTab}
            lines={streams.logLines} unseenErrors={streams.unseenErrors} onClear={streams.clearLogs}
            vmLog={streams.vmLog} logMode={vmLogMode}
            onRefreshVMLog={streams.loadVMLog}
            task={streams.activeTask} runningTasks={streams.runningTasks} onCancelTask={cancelTask}
            host={state?.host} runningVMs={runningVMCount} onCopy={copy}
            onExportDiagnostics={showReadOnly ? undefined : () => { void actions.handleExportDiagnostics() }}
            exportingDiagnostics={actions.diagExporting} hostReady={hostReady}
            onOpenHost={() => setSelected(HOST_ID)}
          />
        )}

        <AppDialogs
          diskCacheSupported={diskCacheSupported} aspectLockSupported={aspectLockSupported}
          runningVMCount={runningVMCount} driverSettings={activeSettings} runnerReady={selectedFeatures.runnerReady}
          onCloseSettings={() => { actions.setShowSettings(false); setEditing(undefined) }}
        />

        {actions.onlineRecoveryTarget && (
          <OnlineRecoveryDialog locale={locale} name={actions.onlineRecoveryTarget} onCancel={() => actions.setOnlineRecoveryTarget(null)} onConfirm={actions.confirmOnlineRecovery} />
        )}

        {actions.diagResult && (
          <DiagnosticsExportDialog
            locale={locale} result={actions.diagResult}
            copyingFile={actions.diagCopyingFile} revealingFile={actions.diagRevealingFile}
            onCopyFile={() => { void actions.handleCopyDiagnosticsFile() }}
            onRevealFile={() => { void actions.handleRevealDiagnosticsFile() }}
            onCopySummary={() => { if (actions.diagResult?.summary_text) void copy(actions.diagResult.summary_text) }}
            onClose={() => actions.setDiagResult(null)}
          />
        )}

        <CommandPalette
          open={cmdPaletteOpen} onOpenChange={setCmdPaletteOpen} locale={locale} theme={theme}
          canToggleTheme={canLight && canDark} vms={vms} transitions={state?.transitions ?? {}}
          displayNames={displayNames} selectedVM={selectedVM} hostAdviceCount={hostAdviceCount}
          selectedFeatures={selectedFeatures} canResume={canSuspendVM(selectedVM)} settingsReady={settingsReady} renderVMIcon={renderVMIconNode}
          onSelectOverview={() => setSelected(OVERVIEW_ID)} onSelectVM={(key) => setSelected(key)}
          onPrimaryVM={actions.primaryAction}
          onOpenVMSettings={openVMSettings}
          onNewVM={() => void wizard.openWizard()} onOpenImages={() => setSelected(INSTALLERS_ID)}
          onOpenPlugins={() => setSelected(PLUGINS_ID)} onOpenHost={() => setSelected(HOST_ID)}
          onOpenTroubleshoot={() => setSelected(TROUBLESHOOT_ID)} onOpenPreferences={() => setSelected(SETTINGS_ID)}
          onOpenAbout={() => setSelected(ABOUT_ID)}
          onOpenLogs={() => streams.openLogs('app')} onToggleTheme={() => setThemeMode(theme === 'light' ? 'dark' : 'light')}
        />

        <div className="rg-layer rg-layer-overlay" data-rg-layer="layer.overlay" aria-hidden="true" />
      </div>
      {/* Outside the isolated shell so toasts stay above dialogs and the overlay layer. */}
      <Toaster items={toasts.items} onRemove={toasts.remove} closeLabel={tr('close')} dir={dir} />
      <ThemeDecorations payload={activeThemePayload} snap={uiStateSnap} locale={locale} />
    </TooltipProvider>
    </AppContext.Provider>
    </ThemeVisualsProvider>
  )
}
