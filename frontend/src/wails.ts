// Backend calls are the Wails-generated bindings (wailsjs/go/app/App). Only
// the calls whose results carry the unions or nil slices added in types.ts are
// re-typed here; everything else passes through unchanged.
//
// At module boot we privately capture `window.go.app.App` and `window.runtime`
// so `hideWailsGlobals()` can remove them from `window` before running any
// Tier-3 interactive theme script without breaking the app's own calls.
import * as Go from '../wailsjs/go/app/App'
import {
  EventsEmit as RawEventsEmit,
  EventsOn as RawEventsOn,
  OnFileDrop as RawOnFileDrop,
  OnFileDropOff as RawOnFileDropOff,
  WindowMinimise as RawWindowMinimise,
  WindowToggleMaximise as RawWindowToggleMaximise,
} from '../wailsjs/runtime/runtime'
import type {
  ActiveThemePayload, AndroidMediaReport, ApfsBootResult, ApfsMountResult, ApfsPartition, AppState, AutoInstallerProviderView, AutoInstallStartRequest, AutoInstallStatus, CachedInstaller, CreatePlan, CreatePlanRequest, DataRootChoice, DiagnosticsExportResult, Distribution, DriverSummary,
  LogEntry, MarketBrowseResult, OfficialAndroidPortal, PluginInfo, PluginUIContributions, ProvisionRequest, RemoteRuntime,
  LinuxRawDisk, LinuxVMImage, LinuxVMInfo, LinuxOSInfo, ScanReport, Task, VMActivityEvent, VMActivityQuery, VMAffinityStatus, VMAffinityUpdate, VMInfo, VMNetworkSettings, VMNetworkPlan,
  VMCreateCheckReport,
  WindowsBootResult, WindowsDisk, WindowsImage, WindowsVMInfo,
} from './types'

type AnyFn = (...args: never[]) => unknown

interface WailsWindow {
  go?: { app?: { App?: Record<string, AnyFn> } }
  runtime?: Record<string, AnyFn>
}

const wailsWin = window as unknown as WailsWindow
const capturedGoApp: Record<string, AnyFn> = wailsWin.go?.app?.App ? { ...wailsWin.go.app.App } : {}
const capturedRuntime: Record<string, AnyFn> = wailsWin.runtime ? { ...wailsWin.runtime } : {}
let globalsHidden = false

const boundGo = {} as typeof Go
for (const key of Object.keys(Go) as Array<keyof typeof Go>) {
  const fn = capturedGoApp[key as string]
  ;(boundGo as Record<string, unknown>)[key as string] = fn
    ? (...args: never[]) => fn(...args)
    : Go[key]
}

/**
 * Hides Wails binding globals (`window.go` and unsafe `window.runtime` methods)
 * before mounting an interactive theme script. Only `ResolveFilePaths`
 * (required internally by Wails's native drag-and-drop bridge) is retained on a
 * frozen runtime stub.
 */
export function hideWailsGlobals(): void {
  if (globalsHidden) return
  globalsHidden = true
  try {
    delete wailsWin.go
    Object.defineProperty(window, 'go', {
      value: undefined,
      writable: false,
      configurable: false,
      enumerable: false,
    })
  } catch (e) {
    // non-configurable in some test environments
    console.warn('[wails] hide window.go failed:', e)
  }
  try {
    const minimalRuntime = typeof capturedRuntime.ResolveFilePaths === 'function'
      ? Object.freeze({ ResolveFilePaths: capturedRuntime.ResolveFilePaths })
      : undefined
    delete wailsWin.runtime
    Object.defineProperty(window, 'runtime', {
      value: minimalRuntime,
      writable: false,
      configurable: false,
      enumerable: false,
    })
  } catch (e) {
    // ignore if non-configurable
    console.warn('[wails] hide window.runtime failed:', e)
  }
}

export function OnFileDrop(
  callback: (x: number, y: number, paths: string[]) => void,
  useDropTarget: boolean,
): void {
  if (typeof capturedRuntime.OnFileDrop === 'function') {
    ;(capturedRuntime.OnFileDrop as (cb: typeof callback, useTarget: boolean) => void)(callback, useDropTarget)
    return
  }
  RawOnFileDrop(callback, useDropTarget)
}

export function OnFileDropOff(): void {
  if (typeof capturedRuntime.OnFileDropOff === 'function') {
    ;(capturedRuntime.OnFileDropOff as () => void)()
    return
  }
  RawOnFileDropOff()
}

export function WindowMinimise(): void {
  if (typeof capturedRuntime.WindowMinimise === 'function') {
    ;(capturedRuntime.WindowMinimise as () => void)()
    return
  }
  RawWindowMinimise()
}

export function WindowToggleMaximise(): void {
  if (typeof capturedRuntime.WindowToggleMaximise === 'function') {
    ;(capturedRuntime.WindowToggleMaximise as () => void)()
    return
  }
  RawWindowToggleMaximise()
}

function eventsOn<T>(eventName: string, cb: (data: T) => void): () => void {
  const off = typeof capturedRuntime.EventsOnMultiple === 'function'
    ? (capturedRuntime.EventsOnMultiple as (name: string, fn: (data: T) => void, max: number) => () => void)(
        eventName,
        cb,
        -1,
      )
    : RawEventsOn(eventName, cb)
  // Unsubscribing notifies the backend over IPC, which throws when the bridge
  // is down (e.g. a browser preview); a failed unsubscribe must not take the
  // unmounting component down with it.
  return () => {
    try {
      off()
    } catch (e) {
      console.warn('[wails] unsubscribe event failed:', eventName, e)
    }
  }
}

function eventsEmit(eventName: string, ...args: unknown[]): void {
  try {
    if (typeof capturedRuntime.EventsEmit === 'function') {
      ;(capturedRuntime.EventsEmit as (name: string, ...data: unknown[]) => void)(eventName, ...args)
      return
    }
    ;(RawEventsEmit as (name: string, ...data: unknown[]) => void)(eventName, ...args)
  } catch (e) {
    // Wails runtime may be unavailable (e.g. standalone preview)
    console.warn('[wails] emit event failed:', eventName, e)
  }
}

export const api = {
  ...boundGo,
  ExportDiagnostics: boundGo.ExportDiagnostics as (driverID: string, name: string) => Promise<DiagnosticsExportResult>,
  GetVMNetworkSettings: boundGo.GetVMNetworkSettings as (name: string) => Promise<VMNetworkSettings>,
  GetVMNetworkPlan: boundGo.GetVMNetworkPlan as (name: string, mode: string, uplink: string) => Promise<VMNetworkPlan>,
	ListNetworkAdapters: boundGo.ListNetworkAdapters as () => Promise<VMNetworkSettings['adapters']>,
  ApplyARMNetwork: boundGo.ApplyARMNetwork,
  ApplyVMNetwork: boundGo.ApplyVMNetwork as (name: string, mode: string, uplink: string) => Promise<VMNetworkSettings>,
  InstallNpcap: boundGo.InstallNpcap as () => Promise<void>,
  GetState: boundGo.GetState as () => Promise<AppState>,
  GetCreatePlan: boundGo.GetCreatePlan as (req: CreatePlanRequest) => Promise<CreatePlan>,
  GetVMActivity: boundGo.GetVMActivity as (query: VMActivityQuery) => Promise<VMActivityEvent[]>,
  OpenDataRootFolder: boundGo.OpenDataRootFolder as () => Promise<void>,
  GetTasks: boundGo.GetTasks as () => Promise<Task[]>,
  GetVMAffinity: boundGo.GetVMAffinity as (driverID: string, name: string) => Promise<VMAffinityStatus>,
  SetVMAffinity: boundGo.SetVMAffinity as (driverID: string, name: string, req: VMAffinityUpdate) => Promise<VMAffinityStatus>,
  GetVMInfo: boundGo.GetVMInfo as (driverID: string, name: string) => Promise<VMInfo>,
  ListInstallers: boundGo.ListInstallers as () => Promise<CachedInstaller[] | null>,
  ListRemoteRuntimes: boundGo.ListRemoteRuntimes as () => Promise<RemoteRuntime[] | null>,
  SuggestDataRoots: boundGo.SuggestDataRoots as () => Promise<DataRootChoice[] | null>,
  ListPlugins: boundGo.ListPlugins as () => Promise<PluginInfo[] | null>,
  InspectPluginArchive: boundGo.InspectPluginArchive as (path: string) => Promise<ScanReport>,
  ScanInstalledPlugin: boundGo.ScanInstalledPlugin as (id: string) => Promise<ScanReport>,
  BrowsePluginMarket: boundGo.BrowsePluginMarket as (query: string, kind: string, includeAlpha: boolean, forceRefresh: boolean) => Promise<MarketBrowseResult>,
  PeekPluginMarket: boundGo.PeekPluginMarket as (query: string, kind: string) => Promise<MarketBrowseResult>,
  InstallMarketPlugin: boundGo.InstallMarketPlugin as (id: string, includeAlpha: boolean) => Promise<PluginInfo>,
  InstallMarketPluginVersion: boundGo.InstallMarketPluginVersion as (id: string, version: string) => Promise<PluginInfo>,
  GetPluginUIContributions: boundGo.GetPluginUIContributions as () => Promise<PluginUIContributions>,
  GetActiveTheme: boundGo.GetActiveTheme as () => Promise<ActiveThemePayload>,
  ListDistributions: boundGo.ListDistributions as () => Promise<Distribution[] | null>,
  ListAndroidPortals: boundGo.ListAndroidPortals as () => Promise<OfficialAndroidPortal[] | null>,
  InspectAndroidMedia: boundGo.InspectAndroidMedia as (path: string) => Promise<AndroidMediaReport>,
  ListDrivers: boundGo.ListDrivers as () => Promise<DriverSummary[] | null>,
  ResolveConfirmRequest: boundGo.ResolveConfirmRequest as (id: string, approved: boolean, durationMinutes: number, untilPhaseExit: boolean) => Promise<void>,
  PauseAgentSession: boundGo.PauseAgentSession as (driverID: string, name: string) => Promise<void>,
  ResumeAgentSession: boundGo.ResumeAgentSession as (driverID: string, name: string) => Promise<void>,
  StopAgentSession: boundGo.StopAgentSession as (driverID: string, name: string) => Promise<void>,
  SetAgentTakeoverPauseSec: boundGo.SetAgentTakeoverPauseSec as (seconds: number) => Promise<void>,
  ListAutoInstallers: boundGo.ListAutoInstallers as (guestFamily: string) => Promise<AutoInstallerProviderView[] | null>,
  PreflightAutoInstall: boundGo.PreflightAutoInstall as (pluginID: string, driverID: string, vmName: string, guestLang: string) => Promise<Record<string, unknown>>,
  StartAutoInstall: boundGo.StartAutoInstall as (req: AutoInstallStartRequest) => Promise<Record<string, unknown>>,
  GetAutoInstallStatus: boundGo.GetAutoInstallStatus as (pluginID: string, driverID: string, vmName: string) => Promise<AutoInstallStatus>,
  ResumeAutoInstall: boundGo.ResumeAutoInstall as (pluginID: string, driverID: string, vmName: string) => Promise<AutoInstallStatus>,
  StopAutoInstall: boundGo.StopAutoInstall as (pluginID: string, driverID: string, vmName: string) => Promise<void>,
  GetAutoInstallDiagnosticSummary: boundGo.GetAutoInstallDiagnosticSummary as (pluginID: string, driverID: string, vmName: string) => Promise<Record<string, unknown>>,
  DownloadAutoInstallOCR: boundGo.DownloadAutoInstallOCR as (pluginID: string, customMirror: string) => Promise<Record<string, unknown>>,
  PrepareVMProvision: boundGo.PrepareVMProvision as (name: string, req: ProvisionRequest) => Promise<void>,
  ListApfsPartitions: boundGo.ListApfsPartitions as () => Promise<ApfsPartition[] | null>,
  MountApfsPartition: boundGo.MountApfsPartition as (partPath: string, fstype: string) => Promise<ApfsMountResult>,
  UnmountApfsPartition: boundGo.UnmountApfsPartition as (partPath: string) => Promise<ApfsMountResult>,
  OpenApfsPartitionFolder: boundGo.OpenApfsPartitionFolder as (partPath: string) => Promise<void>,
  BootApfsPartition: boundGo.BootApfsPartition as (partPath: string, efiPath: string, attachEFI: boolean) => Promise<ApfsBootResult>,
  ListWindowsDisks: boundGo.ListWindowsDisks as () => Promise<WindowsDisk[] | null>,
  BootWindowsDisk: boundGo.BootWindowsDisk as (diskPath: string, systemPartition: string) => Promise<WindowsBootResult>,
  ListWindowsImages: boundGo.ListWindowsImages as () => Promise<WindowsImage[] | null>,
  DownloadWindowsImage: boundGo.DownloadWindowsImage as (id: string) => Promise<string>,
  DeleteWindowsImage: boundGo.DeleteWindowsImage as (id: string) => Promise<void>,
  CreateWindowsVM: boundGo.CreateWindowsVM as (name: string, imageID: string, cpus: number, memoryMiB: number, diskGB: number) => Promise<void>,
  EjectWindowsImage: boundGo.EjectWindowsImage as (name: string) => Promise<void>,
  ListWindowsVMs: boundGo.ListWindowsVMs as () => Promise<WindowsVMInfo[] | null>,
  ListLinuxVMImages: boundGo.ListLinuxVMImages as () => Promise<LinuxVMImage[] | null>,
  ListLinuxRawDisks: boundGo.ListLinuxRawDisks as () => Promise<LinuxRawDisk[] | null>,
  IdentifyLinuxDiskOS: boundGo.IdentifyLinuxDiskOS as (devPath: string) => Promise<LinuxOSInfo | null>,
  DownloadLinuxVMImage: boundGo.DownloadLinuxVMImage as (id: string) => Promise<string>,
  DeleteLinuxVMImage: boundGo.DeleteLinuxVMImage as (id: string) => Promise<void>,
  CreateLinuxVM: boundGo.CreateLinuxVM as (name: string, imageID: string, isoPath: string, cpus: number, memoryMiB: number, diskGB: number) => Promise<void>,
  CreateLinuxVMForFamily: boundGo.CreateLinuxVMForFamily as (name: string, imageID: string, isoPath: string, family: string, cpus: number, memoryMiB: number, diskGB: number) => Promise<void>,
  CheckVMCreate: boundGo.CheckVMCreate as (name: string, imageID: string, isoPath: string, family: string, cpus: number, memoryMiB: number, diskGB: number) => Promise<VMCreateCheckReport | null>,
  GetVMsDir: boundGo.GetVMsDir as () => Promise<[string, string] | null>,
  SetVMsDir: boundGo.SetVMsDir as (dir: string, migrateExisting: boolean) => Promise<void>,
  MoveVMDirectory: boundGo.MoveVMDirectory as (name: string, destRoot: string) => Promise<void>,
  CreateLinuxRawVM: boundGo.CreateLinuxRawVM as (name: string, diskPaths: string[], firmware: string, cpus: number, memoryMiB: number) => Promise<void>,
  ListLinuxVMs: boundGo.ListLinuxVMs as () => Promise<LinuxVMInfo[] | null>,
  StartLinuxVM: boundGo.StartLinuxVM as (name: string) => Promise<void>,
  StopLinuxVM: boundGo.StopLinuxVM as (name: string) => Promise<void>,
  SkipWindowsOOBE: boundGo.SkipWindowsOOBE as (name: string) => Promise<void>,
  SaveFile: boundGo.SaveFile as (title: string, defaultFilename: string, pattern: string) => Promise<string>,
  SaveLinuxVMImageAs: boundGo.SaveLinuxVMImageAs as (id: string, dest: string) => Promise<string>,
  SaveInstallerAs: boundGo.SaveInstallerAs as (name: string, dest: string) => Promise<string>,
  EjectLinuxISO: boundGo.EjectLinuxISO as (name: string) => Promise<void>,
  DeleteLinuxVM: boundGo.DeleteLinuxVM as (name: string) => Promise<void>,
}

export interface ConfirmPrompt {
  id: string
  kind: 'generic' | 'protected_phase' | 'custom_mirror' | string
  plugin_id: string
  plugin_name: string
  publisher?: string
  trust?: string
  vm?: string
  vm_name?: string
  phase?: string
  title: string
  message: string
  confirm_label?: string
  cancel_label?: string
  danger?: boolean
  allow_duration_choice?: boolean
  default_duration_minutes?: number
  prefer_until_phase_exit?: boolean
  origin?: string
}

export interface ConfirmResolvedEvent {
  id: string
  reason?: string
}

export interface MarketInstallProgress {
  id: string
  phase: 'download' | 'install'
  done: number
  total: number
}

export interface ElevationPrompt {
  id: string
  plugin_id: string
  plugin_name: string
  publisher?: string
  trust?: string
  action: string
  needs_reboot?: boolean
  needs_logoff?: boolean
}

export const DROP_NETWORK_VOLUMES_DENIED = 'Network Volumes permission denied'

export const events = {
  onHostDrop: (cb: (payload: { vm: string; drop_id: string; delivered: string[]; skipped?: string[]; mode: string }) => void) => eventsOn('reims:host-drop', cb),
  onHostDropAck: (cb: (payload: { vm: string; drop_id: string; status: string; target_kind?: string; target_label?: string; placed_names?: string[]; error?: string }) => void) => eventsOn('reims:host-drop-ack', cb),
  onTask: (cb: (task: Task) => void) => eventsOn('reims:task', cb),
  onStateChanged: (cb: () => void) => eventsOn('reims:state-changed', cb),
  onApplicationMenuCommand: (cb: (token: number) => void) => eventsOn('reims:application-menu-command', cb),
  onLog: (cb: (entry: LogEntry) => void) => eventsOn('reims:log', cb),
  onVMActivity: (cb: (payload: { vm_key: string }) => void) => eventsOn('reims:vm-activity', cb),
  onRuntimeWarning: (cb: (message: string) => void) => eventsOn('reims:runtime-warning', cb),
  // Market install progress (internal/app/plugins_flow.go InstallMarketPlugin).
  onPluginInstall: (cb: (p: MarketInstallProgress) => void) => eventsOn('reims:plugin-install', cb),
  // Tray menu (internal/app/app.go trayVMAction): "Show in Reims-Go" and "New VM…".
  onTraySelectVM: (cb: (name: string) => void) => eventsOn('reims:tray-select-vm', cb),
  onTrayNewVM: (cb: () => void) => eventsOn('reims:tray-new-vm', cb),
  onTrayDiscardSuspend: (cb: (name: string) => void) => eventsOn('reims:tray-discard-suspend', cb),
  // Closing the window while a download runs (internal/app/app.go beforeClose).
  onConfirmCloseDownloads: (cb: () => void) => eventsOn('reims:confirm-close-downloads', cb),
  // Controlled elevation request from a guest driver plugin (internal/app/elevate_flow.go).
  onElevateRequest: (cb: (req: ElevationPrompt) => void) => eventsOn('reims:elevate-request', cb),
  onElevateResolved: (cb: (id: string) => void) => eventsOn('reims:elevate-resolved', cb),
  // #105 protected-phase, host/ui.confirm, and custom mirror confirmation prompts.
  onConfirmRequest: (cb: (req: ConfirmPrompt) => void) => eventsOn('reims:confirm-request', cb),
  onConfirmResolved: (cb: (ev: ConfirmResolvedEvent | string) => void) => eventsOn('reims:confirm-resolved', cb),
  // Renderer health watchdog & crash reporting (internal/app/ui_health.go).
  onUIPing: (cb: () => void) => eventsOn('reims:ui-ping', cb),
  emitUIPong: () => eventsEmit('reims:ui-pong'),
  emitUIError: (detail: string) => eventsEmit('reims:ui-error', detail),
  emitTheme: (theme: 'light' | 'dark') => eventsEmit('reims:theme', theme),
}
