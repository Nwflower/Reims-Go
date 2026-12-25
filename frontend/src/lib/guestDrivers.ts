import type { CreatePlan, Distribution, DriverSummary, InstallerKind, SettingProperty } from '../types'
import { driverRunnerReady, isMacOSDriver, STAMBHA_DRIVER_ID, STAMBHA_RUNTIME_KIND } from './endpoints'
import { hostCapabilities, needsPortableRuntime, type HostPlatform } from './hostCapabilities'

/** Closed allowlist of guest image/firmware file patterns host-trusted drivers may pick. */
const ALLOWED_GUEST_IMAGE_PATTERNS = new Set([
  '*.ipsw',
  '*.tar.gz',
  '*.tar.xz',
  '*.tar',
  '*.wsl',
  '*.vhdx',
  '*.iso',
  '*.img',
  '*.raw',
  '*.qcow2',
  '*.bin',
  '*.zip',
  '*.tgz',
  '*.fd',
])

export function needsRuntimeSetup(host: HostPlatform, hasRuntime: boolean): boolean {
  return needsPortableRuntime(hostCapabilities(host)) && !hasRuntime
}

export function eligibleGuestDrivers(drivers: DriverSummary[], hasRuntime: boolean, hasStambha = false, host?: HostPlatform): DriverSummary[] {
  return drivers.filter((driver) => {
    if (host && !driverRunnerReady(driver.id, host)) return false
    if (driver.runtime_kind === STAMBHA_RUNTIME_KIND) return hasStambha
    if (!driver.runtime_kind || driver.runtime_kind === 'external' || driver.runtime_kind === 'reims-vmm') return true
    return hasRuntime
  })
}

export function defaultGuestDriver(drivers: DriverSummary[], host: HostPlatform, installerKind?: InstallerKind): DriverSummary | undefined {
  const legacy = drivers.find((driver) => isMacOSDriver(driver.id))
  if (installerKind === 'ipsw' && hostCapabilities(host).hosted_ipsw) {
    return drivers.find((driver) => driver.builtin && driver.id === STAMBHA_DRIVER_ID && !!driver.create_schema?.properties?.restore_ipsw)
  }
  if (installerKind === 'ipsw') return drivers.find((driver) => !!restoreImageField(driver, host))
  if (installerKind) return legacy
  return hostCapabilities(host).provider === 'apple_vz' ? drivers[0] : legacy ?? drivers[0]
}

export function restoreImageField(driver: DriverSummary, host: HostPlatform): string | undefined {
  if (hostCapabilities(host).provider !== 'apple_vz') return undefined
  return Object.entries(driver.create_schema?.properties ?? {}).find(([, prop]) => hasRestoreImagePicker(driver, prop))?.[0]
}

/** Only create schemas supplied by the host's trusted built-ins may request a restore picker. */
export function hasRestoreImagePicker(driver: DriverSummary, prop: SettingProperty): boolean {
  return driver.builtin === true && prop.type === 'string' && prop['x-filePattern'] === '*.ipsw'
}

/**
 * Validates and normalizes the `x-filePattern` declared by a trusted built-in
 * or official sidecar driver's create schema against the closed guest-image
 * extension allowlist. Returns undefined for untrusted third-party drivers,
 * non-string fields, or any unknown or wildcard pattern.
 */
export function filePickerPattern(driver: DriverSummary, prop: SettingProperty): string | undefined {
  if ((driver.builtin !== true && driver.file_picker_allowed !== true) || prop.type !== 'string') return undefined
  const raw = prop['x-filePattern']?.trim()
  if (!raw) return undefined
  const tokens = raw.split(';').map((part) => part.trim().toLowerCase())
  if (tokens.length === 0 || tokens.some((token) => !ALLOWED_GUEST_IMAGE_PATTERNS.has(token))) {
    return undefined
  }
  return tokens.join(';')
}

/** Reports whether a host-trusted driver property supports a native image file picker. */
export function hasGuestImagePicker(driver: DriverSummary, prop: SettingProperty): boolean {
  return filePickerPattern(driver, prop) !== undefined
}

/** Filters official distributions by a driver's supported boot/source modes. */
export function filterDistributionsForModes(
  list: Distribution[],
  supportedModes?: string[],
): Distribution[] {
  const usable = list.filter((d) => (d.supported_boot_modes?.length ?? 0) > 0)
  if (!supportedModes || supportedModes.length === 0) return usable
  const allowed = new Set(supportedModes.map((m) => m.trim().toLowerCase()))
  return usable.filter((d) =>
    d.supported_boot_modes.some((mode) => allowed.has(mode.trim().toLowerCase())),
  )
}

/** Reports whether a driver targets Android guest OS images/ROMs. */
export function isAndroidDriver(driver?: Pick<DriverSummary, 'id' | 'capabilities'> | null): boolean {
  if (!driver) return false
  if (driver.capabilities?.includes('adb')) return true
  return driver.id.toLowerCase().includes('android')
}

/** Extracts the user-selected local Android media path from driver form values. */
export function selectedAndroidMediaPath(driverOpts: Record<string, unknown>): string {
  for (const key of ['image_path', 'rom_path', 'iso_path', 'media_path', 'payload_path']) {
    const val = driverOpts[key]
    if (typeof val === 'string' && val.trim()) return val.trim()
  }
  return ''
}

/** Merges CreatePlan default options into untouched driver form fields. */
export function mergeDriverPlanOptions(
  current: Record<string, unknown>,
  plan?: Pick<CreatePlan, 'options'> | null,
): Record<string, unknown> {
  const planOpts = plan?.options
  if (!planOpts || typeof planOpts !== 'object') return current
  let changed = false
  const next = { ...current }
  for (const [key, value] of Object.entries(planOpts)) {
    if (next[key] === undefined || next[key] === '') {
      next[key] = value
      changed = true
    }
  }
  return changed ? next : current
}

/** Parses a completed distro-download task result and maps downloaded paths onto the driver's create schema fields. */
export function mapDistroDownloadToOptions(
  rawResult: string | undefined,
  schemaProps?: Record<string, SettingProperty>,
): Record<string, string> {
  if (!rawResult || !schemaProps) return {}
  let parsed: Record<string, unknown>
  try {
    const val = JSON.parse(rawResult)
    if (!val || typeof val !== 'object' || Array.isArray(val)) return {}
    parsed = val as Record<string, unknown>
  } catch {
    return {}
  }
  const out: Record<string, string> = {}
  const assign = (resultKey: string, candidates: string[]) => {
    const v = parsed[resultKey]
    if (typeof v !== 'string' || !v.trim()) return
    for (const field of candidates) {
      if (Object.prototype.hasOwnProperty.call(schemaProps, field)) {
        out[field] = v.trim()
        return
      }
    }
  }
  assign('rootfs_path', ['rootfs_path', 'rootfs'])
  assign('kernel', ['kernel'])
  assign('initrd', ['initrd'])
  assign('disk', ['disk', 'disk_path'])
  return out
}

/** Derives the distro-download mode key matching backend selectDistroAssets. */
export function distroDownloadModeKey(supportedModes?: string[]): string {
  if (!supportedModes || supportedModes.length === 0) return ''
  const modes = new Set<string>()
  for (const raw of supportedModes) {
    let norm = raw.trim().toLowerCase()
    if (norm === 'rootfs' || norm === 'catalog') norm = 'wsl-rootfs'
    if (norm) modes.add(norm)
  }
  if (modes.has('wsl-rootfs') && !modes.has('linux-direct') && !modes.has('cloud-image')) {
    return 'wsl-rootfs'
  }
  if (modes.has('linux-direct') || modes.has('cloud-image')) {
    return 'vmm'
  }
  return [...modes][0] ?? ''
}

/** Finds the latest distro-download task for a given distribution ID (and optional mode key). */
export function findDistroDownloadTask<T extends { kind: string; vm?: string }>(
  tasks: T[],
  distroID: string,
  modeKey?: string,
): T | undefined {
  const id = distroID.trim().toLowerCase()
  if (!id) return undefined
  const mode = modeKey?.trim().toLowerCase() ?? ''
  const exact = mode ? `distro:${id}:${mode}` : ''
  const prefix = mode ? `${exact}:` : `distro:${id}:`
  for (let i = tasks.length - 1; i >= 0; i--) {
    const task = tasks[i]
    if (task.kind !== 'distro-download') continue
    const vm = (task.vm ?? '').toLowerCase()
    if (mode ? (vm === exact || vm.startsWith(prefix)) : vm.startsWith(prefix)) {
      return task
    }
  }
  return undefined
}
