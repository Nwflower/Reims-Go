import { hostCapabilities, type HostPlatform } from './hostCapabilities'
import type { InstalledRuntime, VMDetail, VMEndpoint, VMInfo, VMListItem } from '../types'

// Guest family, driver capabilities and endpoint ordering.
// Everything here is pure so node:test can load it (scripts/test-endpoints.mjs).

export const FYRUN_ARM64_DRIVER_ID = 'builtin.driver.macos-arm64-fyrun'

export function arm64MacOSLabel(driverID?: string, version?: string): string {
  if (driverID !== FYRUN_ARM64_DRIVER_ID) return ''
  return version?.trim() ? `macOS ${version.trim()}` : 'macOS'
}

const APPLE_VZ_DRIVER = 'builtin.driver.apple-vz'
const BUILTIN_MACOS_DRIVER = 'builtin.driver.reims-macos'
const LINUX_FYRUN_DRIVER_ID = 'reims.driver.linux-fyrun'
export const STAMBHA_DRIVER_ID = 'builtin.driver.stambha'
/** Built-in ARM64 macOS drivers that restore a local IPSW, in order of preference. */
export const ARM64_RESTORE_DRIVER_IDS: readonly string[] = [FYRUN_ARM64_DRIVER_ID, STAMBHA_DRIVER_ID]
export const STAMBHA_RUNTIME_KIND = 'stambha-hosted'
export const FYRUN_RUNTIME_KIND = 'fyrun'
export const FYRUN_MACOS_CAPABILITY = 'x86-macos-q35'

export type VMLogMode = 'app' | 'serial' | 'fyrun' | 'driver'

export function hasStambhaRuntime(runtimes?: InstalledRuntime[] | null): boolean {
  return runtimes?.some((rt) => rt.kind === STAMBHA_RUNTIME_KIND && rt.manifest.runtime_api === '0.1.0') ?? false
}

export type GuestFamily = 'macos' | 'linux' | 'windows' | 'android' | ''

const GUEST_FAMILIES: readonly string[] = ['macos', 'linux', 'windows', 'android']

/** The builtin macOS driver (or a legacy VM entry without a driver id). */
export function isMacOSDriver(driverID?: string | null): boolean {
  return !driverID || driverID === BUILTIN_MACOS_DRIVER
}

export function canShowMacOSRestorePoints(detail: Pick<VMDetail, 'disk' | 'has_installer' | 'recovery_mode'> | null): boolean {
  if (!detail || detail.has_installer || detail.recovery_mode) return false
  // Backend detail formatting may append format/controller metadata in parentheses.
  const diskPath = (detail.disk ?? '').trim().replace(/ \([^()]*\)$/, '').trim()
  return /\.qcow2$/i.test(diskPath)
}

interface GuestRef {
  driver_id?: string
  guest_os?: { family?: string } | null
}

/**
 * The guest family of a VM: what the driver reports, else macOS for the builtin
 * macOS driver, else empty (unknown).
 */
export function guestFamilyOf(vm?: GuestRef | null): GuestFamily {
  if (!vm) return ''
  const family = vm.guest_os?.family
  if (family && GUEST_FAMILIES.includes(family)) return family as GuestFamily
  return isMacOSDriver(vm.driver_id) || vm.driver_id === FYRUN_ARM64_DRIVER_ID ? 'macos' : ''
}

export function hasCap(caps: readonly string[] | null | undefined, capability: string): boolean {
  return !!caps && caps.includes(capability)
}

/** Hosted VMs are managed by their driver rather than a host-owned VM process. */
export function isHosted(caps: readonly string[] | null | undefined): boolean {
  return hasCap(caps, 'hosted')
}

/** The built-in runners depend on their host backend. External drivers decide independently. */
export function driverRunnerReady(driverID?: string, host?: HostPlatform): boolean {
  const caps = hostCapabilities(host)
  if (driverID === APPLE_VZ_DRIVER) return caps.runner === 'ready'
  if (caps.provider === 'whpx' && caps.virtualization === 'unsupported' && isMacOSDriver(driverID)) return false
  return true
}

function isFyRunDriver(driverID?: string | null): boolean {
  return !!driverID && (driverID === LINUX_FYRUN_DRIVER_ID || driverID.endsWith('-fyrun'))
}

/** Picks the log tab presentation for the selected VM (FyRun, legacy QEMU, or hosted driver). */
export function resolveVMLogMode(opts: {
  selectedVM?: Pick<VMListItem, 'driver_id' | 'state' | 'capabilities'> | null
  selectedIsMacOS: boolean
  driverLogMode: 'app' | 'serial' | 'driver'
  fyrunMacOSActive: boolean
}): VMLogMode {
  const { selectedVM, selectedIsMacOS, driverLogMode, fyrunMacOSActive } = opts
  if (!selectedVM || selectedVM.state === 'driver_unavailable') return 'app'
  if (selectedIsMacOS) {
    return fyrunMacOSActive || hasCap(selectedVM.capabilities, FYRUN_RUNTIME_KIND) ? 'fyrun' : 'serial'
  }
  if (driverLogMode === 'serial' && isFyRunDriver(selectedVM.driver_id)) {
    return 'fyrun'
  }
  return driverLogMode
}

/** The desktop agent currently accepts the Linux FyRun configuration format. */
export function canStartNativeMode(
  vm: Pick<VMListItem, 'driver_id' | 'state' | 'headless' | 'capabilities'> | VMInfo | null | undefined,
  state: string | undefined,
  features: Pick<VMFeatures, 'runnerReady' | 'window'>,
): boolean {
  return vm?.driver_id === LINUX_FYRUN_DRIVER_ID && vm.state === 'stopped' && state === 'stopped'
    && !vm.headless && features.runnerReady && features.window && hasCap(vm.capabilities, 'native_display')
}

export interface VMFeatures {
  runnerReady: boolean
  macos: boolean
  hosted: boolean
  snapshot: boolean
  clone: boolean
  resize: boolean
  affinity: boolean
  fullscreen: boolean
  screenshot: boolean
  sendText: boolean
  suspend: boolean
  /** A VM window the host can bring forward. */
  window: boolean
}

/** A saved VM can remain resumable after new saves have been disabled. */
export function canSuspendOrResume(vm?: Pick<VMListItem, 'capabilities' | 'state'>): boolean {
  return hasCap(vm?.capabilities, 'suspend') || (vm?.state === 'suspended' && hasCap(vm.capabilities, 'resume'))
}

export function vmFeatures(vm?: { driver_id?: string; capabilities?: readonly string[] | null; driver_data?: Record<string, unknown> } | null, host?: HostPlatform): VMFeatures {
  const caps = vm?.capabilities
  if (isMacOSDriver(vm?.driver_id)) {
    return {
      runnerReady: true, macos: true, hosted: false, snapshot: true, clone: true, resize: true, affinity: true,
      fullscreen: true, screenshot: true, sendText: true, suspend: hasCap(caps, 'suspend'), window: true,
    }
  }
  const hosted = isHosted(caps)
  const runnerReady = driverRunnerReady(vm?.driver_id, host)
  const headless = vm?.driver_data?.headless_restore === true
  return {
    runnerReady, macos: false,
    hosted,
    snapshot: hasCap(caps, 'snapshot'),
    clone: hasCap(caps, 'cow_clone'),
    resize: hasCap(caps, 'resize'),
    affinity: hasCap(caps, 'affinity') && !hosted,
    fullscreen: !headless && (!hosted || hasCap(caps, 'native_display')),
    screenshot: !headless && (hasCap(caps, 'console') || (hasCap(caps, 'qmp') && !hosted)),
    sendText: hasCap(caps, 'console') || (hasCap(caps, 'qmp') && !hosted),
    suspend: hasCap(caps, 'suspend'),
    window: runnerReady && !headless && (!hosted || hasCap(caps, 'window') || hasCap(caps, 'native_display')),
  }
}

/** Highest priority first: the first ready endpoint in this order is the primary hosted action. */
export const ENDPOINT_PRIORITY = ['vmconnect', 'rdp', 'wsl', 'ssh', 'adb'] as const

type EndpointKind = (typeof ENDPOINT_PRIORITY)[number]

export type EndpointAction = 'open' | 'terminal' | 'vscode' | 'config' | 'edit' | 'shell' | 'copy'

const ACTIONS: Record<EndpointKind, readonly EndpointAction[]> = {
  ssh: ['terminal', 'vscode', 'config'],
  wsl: ['terminal', 'vscode'],
  rdp: ['open'],
  vmconnect: ['open', 'edit'],
  adb: ['shell', 'copy'],
}

function rank(kind: string): number {
  const i = (ENDPOINT_PRIORITY as readonly string[]).indexOf(kind)
  return i < 0 ? ENDPOINT_PRIORITY.length : i
}

function isEndpointKind(kind: string): kind is EndpointKind {
  return rank(kind) < ENDPOINT_PRIORITY.length
}

/** Every action a kind offers; the first one is its default action. */
export function endpointActions(kind: string): EndpointAction[] {
  return isEndpointKind(kind) ? [...ACTIONS[kind]] : []
}

/** What a primary header button runs for this kind. */
export function defaultEndpointAction(kind: string): EndpointAction | undefined {
  return endpointActions(kind)[0]
}

/** Actions left once the default one is promoted to the header. */
export function secondaryEndpointActions(kind: string): EndpointAction[] {
  return endpointActions(kind).slice(1)
}

interface EndpointSplit {
  /** The highest-priority ready endpoint; absent when none is ready. */
  primary?: VMEndpoint
  /** All other endpoints in priority order, never the primary one. */
  rest: VMEndpoint[]
}

/** Endpoints in priority order (unknown kinds last); the order the page lists them in. */
export function orderEndpoints(endpoints: readonly VMEndpoint[] | null | undefined): VMEndpoint[] {
  return (endpoints ?? []).filter((ep): ep is VMEndpoint => !!ep).sort((a, b) => rank(a.kind) - rank(b.kind))
}

export function splitEndpoints(endpoints: readonly VMEndpoint[] | null | undefined): EndpointSplit {
  const list = (endpoints ?? []).filter((ep): ep is VMEndpoint => !!ep)
  let primaryIdx = -1
  list.forEach((ep, i) => {
    if (!ep.ready || !isEndpointKind(ep.kind)) return
    if (primaryIdx < 0 || rank(ep.kind) < rank(list[primaryIdx].kind)) primaryIdx = i
  })
  const rest = orderEndpoints(list.filter((_, i) => i !== primaryIdx))
  return primaryIdx < 0 ? { rest } : { primary: list[primaryIdx], rest }
}

/** A display window takes precedence over remote access; shell-only drivers keep their endpoint shortcut. */
export function primaryVMAccess(features: VMFeatures, endpoints?: readonly VMEndpoint[] | null):
  { kind: 'window' } | { kind: 'endpoint'; endpoint: VMEndpoint } | undefined {
  if (features.window) return { kind: 'window' }
  if (!features.hosted) return
  const { primary } = splitEndpoints(endpoints)
  if (primary) return { kind: 'endpoint', endpoint: primary }
}

/** A stable React key for an endpoint row. */
export function endpointKey(ep: VMEndpoint): string {
  return [ep.kind, ep.host ?? '', ep.port ?? '', ep.distro ?? '', ep.vm ?? '', ep.serial ?? ''].join('|')
}

/**
 * The VM model the page shows for a non-macOS VM: the detail the driver gave
 * (if loaded), with the state, phase, readiness and endpoints taken from the
 * polled list entry, which is the fresher source (a missing field there means
 * "none", not "unchanged"). Capabilities and guest OS fall back to the detail.
 */
export function liveVMInfo(item: VMListItem, info?: VMInfo | null): VMInfo {
  const base: VMInfo = info && info.name === item.name && (info.driver_id ?? '') === (item.driver_id ?? '')
    ? info
    : { name: item.name, driver_id: item.driver_id ?? '', state: item.state }
  return {
    ...base,
    state: item.state,
    capabilities: item.capabilities ?? base.capabilities,
    guest_os: item.guest_os ?? base.guest_os,
    phase: item.phase,
    ready: item.ready,
    endpoints: item.endpoints,
  }
}
