import type { I18nKey } from '../i18n'
import type { FyRunStatus, InstalledRuntime, MigrationBlocker, MigrationBlockerCode, RemoteRuntime } from '../types'
import { FYRUN_MACOS_CAPABILITY, FYRUN_RUNTIME_KIND, STAMBHA_RUNTIME_KIND } from './endpoints'
import type { HostPlatform } from './hostCapabilities'

export function sameRuntimeId(a: string, b: string): boolean {
  const [baseA, revA = ''] = a.split('-', 2)
  const [baseB, revB = ''] = b.split('-', 2)
  return revA === revB && (baseA.startsWith(baseB) || baseB.startsWith(baseA))
}

interface RuntimeStatus {
  active?: InstalledRuntime
  latestCommit: string
  activeIsLatest: boolean
  latestInstalled: boolean
  updatable: boolean
  switchRecommended: boolean
}

interface ResolvedFyRunStatus {
  runtime?: InstalledRuntime
  state: 'ready' | 'not_ready' | 'failed'
  macosQ35: boolean
  reported: boolean
}

export function isDefaultRuntime(rt: InstalledRuntime): boolean {
  return !rt.kind || rt.kind === 'reims-vgpu'
}

export function isFyRunRuntime(rt?: InstalledRuntime | null): boolean {
  const kind = (rt?.kind || rt?.manifest?.kind || '').trim().toLowerCase()
  return kind === FYRUN_RUNTIME_KIND
}

export function hasRuntimeCapability(rt: InstalledRuntime | null | undefined, capability: string): boolean {
  const target = capability.trim().toLowerCase()
  if (!target) return false
  return rt?.manifest?.capabilities?.some((c) => c.trim().toLowerCase() === target) ?? false
}

function isFyRunMacOSHost(host?: Pick<HostPlatform, 'os' | 'arch'> | null): boolean {
  return host?.os === 'windows' && host?.arch === 'amd64'
}

export function resolveFyRunStatus(
  runtimes?: readonly InstalledRuntime[] | null,
  status?: FyRunStatus | null,
  host?: Pick<HostPlatform, 'os' | 'arch'> | null,
): ResolvedFyRunStatus {
  if (status) {
    const state: ResolvedFyRunStatus['state'] = status.state === 'ready'
      ? 'ready'
      : status.state === 'failed'
        ? 'failed'
        : 'not_ready'
    const reported = Boolean(status.runtime) || state === 'ready' || isFyRunMacOSHost(host)
    return {
      runtime: status.runtime,
      state,
      macosQ35: Boolean(status[FYRUN_MACOS_CAPABILITY]),
      reported,
    }
  }
  const list = (runtimes ?? []).filter(isFyRunRuntime)
  const runtime = list.find((rt) => rt.active) ?? list.find((rt) => !rt.bundled_with)
  if (!runtime) {
    return { state: 'not_ready', macosQ35: false, reported: false }
  }
  return {
    runtime,
    state: 'ready',
    macosQ35: hasRuntimeCapability(runtime, FYRUN_MACOS_CAPABILITY),
    reported: true,
  }
}

export function hasFyRunMacOSRuntime(
  runtimes?: readonly InstalledRuntime[] | null,
  status?: FyRunStatus | null,
): boolean {
  const resolved = resolveFyRunStatus(runtimes, status)
  return resolved.state === 'ready' && resolved.macosQ35
}

export function isFyRunMacOSActive(
  runtimes?: readonly InstalledRuntime[] | null,
  activeRuntime?: InstalledRuntime | null,
  status?: FyRunStatus | null,
): boolean {
  if (isFyRunRuntime(activeRuntime)) return true
  if (activeRuntime && isDefaultRuntime(activeRuntime)) return false
  return hasFyRunMacOSRuntime(runtimes, status)
}

export function isFyRunPrimaryRuntime(
  runtimes?: readonly InstalledRuntime[] | null,
  activeRuntime?: InstalledRuntime | null,
  status?: FyRunStatus | null,
  host?: Pick<HostPlatform, 'os' | 'arch'> | null,
): boolean {
  const resolved = resolveFyRunStatus(runtimes, status, host)
  return resolved.reported && ((resolved.state === 'ready' && resolved.macosQ35) || resolved.runtime != null || !activeRuntime || isFyRunMacOSHost(host))
}

export function isFyRunRemoteRuntime(rt?: RemoteRuntime | null): boolean {
  return (rt?.kind || '').trim().toLowerCase() === FYRUN_RUNTIME_KIND
}

export function describeFyRunRuntimeStatus(
  runtimes?: readonly InstalledRuntime[] | null,
  status?: FyRunStatus | null,
  latest?: RemoteRuntime,
  host?: Pick<HostPlatform, 'os' | 'arch'> | null,
): RuntimeStatus & { info: ResolvedFyRunStatus } {
  const info = resolveFyRunStatus(runtimes, status, host)
  const fyrunInstalled = (runtimes ?? []).filter((rt) => isFyRunRuntime(rt) && !rt.bundled_with)
  const active = info.runtime
  const activeReady = info.state === 'ready' && info.macosQ35 && !!active
  const compatibleLatest = latest && isFyRunRemoteRuntime(latest) ? latest : undefined
  const latestCommit = compatibleLatest?.commit ?? ''
  const activeIsLatest = activeReady && !!latestCommit && sameRuntimeId(active.commit, latestCommit)
  const latestInstalled = !!latestCommit && fyrunInstalled.some(
    (rt) => sameRuntimeId(rt.commit, latestCommit) && hasRuntimeCapability(rt, FYRUN_MACOS_CAPABILITY),
  )
  const updatable = !!latestCommit && (!latestInstalled || info.state === 'failed' || !activeReady)
  const switchRecommended = activeReady && !!latestCommit && !activeIsLatest && latestInstalled
  return { info, active, latestCommit, activeIsLatest, latestInstalled, updatable, switchRecommended }
}

export function hasInstalledStambhaRuntime(runtimes?: readonly InstalledRuntime[] | null): boolean {
  return (runtimes ?? []).some((rt) => rt.kind === STAMBHA_RUNTIME_KIND && !rt.bundled_with)
}

export function formatQemuVersion(raw?: string): string {
  if (!raw) return ''
  const cleaned = raw.replace(/^QEMU emulator version\s*/i, 'QEMU ').trim()
  const m = /^(.*?)\s*\[(.+)\]$/.exec(cleaned)
  return m ? `${m[1].trim()} · ${m[2].trim()}` : cleaned
}

export function formatRuntimeVersion(
  rt?: InstalledRuntime | null,
  labels?: { macosQ35Ready?: string; macosQ35Missing?: string },
): string {
  if (!rt) return ''
  if (isFyRunRuntime(rt)) {
    const name = rt.manifest?.name?.trim() || 'FyRun'
    const api = rt.manifest?.runtime_api?.trim()
    const capLabel = labels
      ? (hasRuntimeCapability(rt, FYRUN_MACOS_CAPABILITY) ? labels.macosQ35Ready : labels.macosQ35Missing)
      : ''
    return [name, api ? `API ${api}` : '', capLabel].filter(Boolean).join(' · ')
  }
  const qemu = formatQemuVersion(rt.manifest?.qemu_version)
  if (qemu) return qemu
  const name = rt.manifest?.name?.trim()
  const api = rt.manifest?.runtime_api?.trim()
  return [name, api ? `API ${api}` : ''].filter(Boolean).join(' · ')
}

export const MIGRATION_GUIDANCE_BLOCKERS: readonly MigrationBlockerCode[] = [
  'active_qemu_pid',
  'legacy_suspend',
  'mid_install_sata',
  'disk_incompatible',
  'custom_efi',
]

const MIGRATION_BLOCKER_KEYS: Record<MigrationBlockerCode, I18nKey> = {
  fyrun_running: 'fyrunMigrationBlocker_fyrun_running',
  active_qemu_pid: 'fyrunMigrationBlocker_active_qemu_pid',
  legacy_suspend: 'fyrunMigrationBlocker_legacy_suspend',
  mid_install_sata: 'fyrunMigrationBlocker_mid_install_sata',
  disk_incompatible: 'fyrunMigrationBlocker_disk_incompatible',
  custom_efi: 'fyrunMigrationBlocker_custom_efi',
  invalid_opencore: 'fyrunMigrationBlocker_invalid_opencore',
  unsupported_vm: 'fyrunMigrationBlocker_unsupported_vm',
}

export function migrationBlockerKey(blocker: MigrationBlockerCode | Pick<MigrationBlocker, 'code'>): I18nKey {
  const code = typeof blocker === 'string' ? blocker : blocker.code
  return MIGRATION_BLOCKER_KEYS[code]
}

export function runtimePackages(installed: InstalledRuntime[]) {
  const modes = new Map(installed.filter((rt) => rt.bundled_with).map((rt) => [rt.bundled_with, rt]))
  return installed.filter((rt) => !rt.bundled_with).map((runtime) => ({
    runtime, legacy: isDefaultRuntime(runtime) ? modes.get(runtime.commit) : undefined,
  }))
}

export function describeRuntimeStatus(runtimes: InstalledRuntime[], latest?: RemoteRuntime): RuntimeStatus {
  const installed = runtimes.filter(isDefaultRuntime)
  const active = installed.find((i) => i.active) ?? (installed.length === 1 && !installed[0].bundled_with ? installed[0] : undefined)
  const latestCommit = latest?.commit ?? ''
  const activeIsLatest = !!active && !!latestCommit && sameRuntimeId(active.bundled_with || active.commit, latestCommit)
  const latestInstalled = !!latestCommit && installed.some((i) => !i.bundled_with && sameRuntimeId(i.commit, latestCommit))
  const updatable = !!latestCommit && !latestInstalled
  const switchRecommended = !!active && !!latestCommit && !activeIsLatest && latestInstalled
  return { active, latestCommit, activeIsLatest, latestInstalled, updatable, switchRecommended }
}
