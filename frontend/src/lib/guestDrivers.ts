import type { CreatePlan, Distribution, DriverSummary, InstallerKind, SettingProperty } from '../types'
import { driverRunnerReady, isMacOSDriver, STAMBHA_DRIVER_ID, STAMBHA_RUNTIME_KIND } from './endpoints'
import { hostCapabilities, type HostPlatform } from './hostCapabilities'

/** Closed allowlist of guest image file patterns trusted built-in drivers may pick. */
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
])

export function needsRuntimeSetup(host: HostPlatform, hasRuntime: boolean): boolean {
  return hostCapabilities(host).windows_runtime && !hasRuntime
}

export function eligibleGuestDrivers(drivers: DriverSummary[], hasRuntime: boolean, hasStambha = false, host?: HostPlatform): DriverSummary[] {
  return drivers.filter((driver) => {
    if (host && !driverRunnerReady(driver.id, host)) return false
    if (driver.runtime_kind === STAMBHA_RUNTIME_KIND) return hasStambha
    if (!driver.runtime_kind || driver.runtime_kind === 'external' || driver.runtime_kind !== 'reims-vgpu') return true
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
 * driver's create schema against the closed guest-image extension allowlist.
 * Returns undefined for third-party drivers, non-string fields, or any unknown
 * or wildcard pattern.
 */
export function filePickerPattern(driver: DriverSummary, prop: SettingProperty): string | undefined {
  if (driver.builtin !== true || prop.type !== 'string') return undefined
  const raw = prop['x-filePattern']?.trim()
  if (!raw) return undefined
  const tokens = raw.split(';').map((part) => part.trim().toLowerCase())
  if (tokens.length === 0 || tokens.some((token) => !ALLOWED_GUEST_IMAGE_PATTERNS.has(token))) {
    return undefined
  }
  return tokens.join(';')
}

/** Reports whether a trusted built-in driver property supports a native image file picker. */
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
  const matched = usable.filter((d) =>
    d.supported_boot_modes.some((mode) => allowed.has(mode.trim().toLowerCase())),
  )
  return matched.length > 0 ? matched : usable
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
