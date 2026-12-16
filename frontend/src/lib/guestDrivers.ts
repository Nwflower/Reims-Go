import type { DriverSummary, InstallerKind, SettingProperty } from '../types'
import { driverRunnerReady, GOLDEN_GATE_DRIVER_ID, GOLDEN_GATE_RUNTIME_KIND, isMacOSDriver, STAMBHA_DRIVER_ID, STAMBHA_RUNTIME_KIND } from './endpoints'
import { hostCapabilities, type HostPlatform } from './hostCapabilities'

export function needsRuntimeSetup(host: HostPlatform, hasRuntime: boolean): boolean {
  return hostCapabilities(host).windows_runtime && !hasRuntime
}

export function eligibleGuestDrivers(drivers: DriverSummary[], hasRuntime: boolean, hasStambha = false, host?: HostPlatform, hasGoldenGate = false): DriverSummary[] {
  return drivers.filter((driver) => {
    if (host && !driverRunnerReady(driver.id, host)) return false
    if (driver.runtime_kind === STAMBHA_RUNTIME_KIND) return hasStambha
    if (driver.runtime_kind === GOLDEN_GATE_RUNTIME_KIND) {
      if (host && !hostCapabilities(host).windows_runtime) return false
      return hasGoldenGate || driver.builtin === true
    }
    return driver.runtime_kind === 'external' || hasRuntime
  })
}

export function defaultGuestDriver(drivers: DriverSummary[], host: HostPlatform, installerKind?: InstallerKind): DriverSummary | undefined {
  const legacy = drivers.find((driver) => isMacOSDriver(driver.id))
  if (installerKind === 'ipsw') {
    const caps = hostCapabilities(host)
    if (caps.hosted_ipsw) {
      const stambha = drivers.find((driver) => driver.builtin && driver.id === STAMBHA_DRIVER_ID && !!driver.create_schema?.properties?.restore_ipsw)
      if (stambha) return stambha
    }
    if (caps.windows_runtime) {
      const gg = drivers.find((driver) => driver.builtin && driver.id === GOLDEN_GATE_DRIVER_ID && !!driver.create_schema?.properties?.restore_ipsw)
      if (gg) return gg
    }
    return drivers.find((driver) => !!restoreImageField(driver, host))
  }
  if (installerKind) return legacy
  return hostCapabilities(host).provider === 'apple_vz' ? drivers[0] : legacy ?? drivers[0]
}

export function restoreImageField(driver: DriverSummary, host: HostPlatform): string | undefined {
  const caps = hostCapabilities(host)
  if (driver.id === GOLDEN_GATE_DRIVER_ID) {
    if (!caps.windows_runtime) return undefined
  } else if (caps.provider !== 'apple_vz') {
    return undefined
  }
  return Object.entries(driver.create_schema?.properties ?? {}).find(([, prop]) => hasRestoreImagePicker(driver, prop))?.[0]
}

/** Only create schemas supplied by the host's trusted built-ins may request a restore picker. */
export function hasRestoreImagePicker(driver: DriverSummary, prop: SettingProperty): boolean {
  return driver.builtin === true && prop.type === 'string' && prop['x-filePattern'] === '*.ipsw'
}
