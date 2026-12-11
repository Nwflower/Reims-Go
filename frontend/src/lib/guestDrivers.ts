import type { DriverSummary, HostReport, InstallerKind, SettingProperty } from '../types'
import { isMacOSDriver, STAMBHA_DRIVER_ID, STAMBHA_RUNTIME_KIND } from './endpoints'

type HostPlatform = Pick<HostReport, 'os' | 'arch'>

export function isAppleSilicon(host?: HostPlatform): boolean {
  return host?.os === 'darwin' && host.arch === 'arm64'
}

export function needsRuntimeSetup(host: HostPlatform, hasRuntime: boolean): boolean {
  return !isAppleSilicon(host) && !hasRuntime
}

export function eligibleGuestDrivers(drivers: DriverSummary[], hasRuntime: boolean, hasStambha = false): DriverSummary[] {
  return drivers.filter((driver) => {
    if (driver.runtime_kind === STAMBHA_RUNTIME_KIND) return hasStambha
    return driver.runtime_kind === 'external' || hasRuntime
  })
}

export function defaultGuestDriver(drivers: DriverSummary[], host: HostPlatform, installerKind?: InstallerKind): DriverSummary | undefined {
  const legacy = drivers.find((driver) => isMacOSDriver(driver.id))
  if (installerKind === 'ipsw' && host.os === 'windows' && host.arch === 'amd64') {
    return drivers.find((driver) => driver.builtin && driver.id === STAMBHA_DRIVER_ID && !!driver.create_schema?.properties?.restore_ipsw)
  }
  if (installerKind === 'ipsw') return drivers.find((driver) => !!restoreImageField(driver, host))
  if (installerKind) return legacy
  return isAppleSilicon(host) ? drivers[0] : legacy ?? drivers[0]
}

export function restoreImageField(driver: DriverSummary, host: HostPlatform): string | undefined {
  if (!isAppleSilicon(host)) return undefined
  return Object.entries(driver.create_schema?.properties ?? {}).find(([, prop]) => hasRestoreImagePicker(driver, prop))?.[0]
}

/** Only create schemas supplied by the host's trusted built-ins may request a restore picker. */
export function hasRestoreImagePicker(driver: DriverSummary, prop: SettingProperty): boolean {
  return driver.builtin === true && prop.type === 'string' && prop['x-filePattern'] === '*.ipsw'
}
