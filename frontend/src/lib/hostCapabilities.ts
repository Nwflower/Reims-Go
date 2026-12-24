import type { host } from '../../wailsjs/go/models'

type Status = 'unsupported' | 'not_ready' | 'probing' | 'failed' | 'ready' | 'authorization_required'
export type UpdateMode = 'automatic' | 'manual' | 'unavailable'
export type HostCapabilities = Omit<host.Capabilities, 'provider' | 'virtualization' | 'runner' | 'update' | 'credentials' | 'convertValues'> & {
  provider: 'whpx' | 'apple_vz' | 'none'
  virtualization: Status
  runner: Status
  update: UpdateMode
  credentials: 'keychain' | 'dpapi' | 'unsupported'
}

export type HostPlatform = Pick<host.Report, 'os' | 'arch' | 'apple_virtualization'> & {
  capabilities?: HostCapabilities
  whpx?: string
}

// The only compatibility path for older reports without host capabilities.
export function hostCapabilities(host?: HostPlatform): HostCapabilities {
  if (host?.capabilities) return host.capabilities
  const windows = host?.os === 'windows'
  const whpx = windows && host?.arch !== 'arm64' && host?.whpx !== 'unsupported'
  const mac = host ? host.os === 'darwin' : typeof navigator !== 'undefined' && navigator.platform.startsWith('Mac')
  const native = mac && host?.arch === 'arm64'
  const ready = native ? host?.apple_virtualization?.ready : whpx && host?.whpx === 'ready'
  return {
    provider: native ? 'apple_vz' : windows ? 'whpx' : 'none',
    virtualization: ready ? 'ready' : native || whpx ? 'not_ready' : 'unsupported',
    runner: native ? (ready ? 'ready' : 'not_ready') : 'unsupported',
    update: windows ? 'automatic' : mac ? 'manual' : 'unavailable',
    credentials: windows ? 'dpapi' : 'unsupported',
    cpu_affinity: windows, performance_cores: windows, processor_scheduling: windows,
    hypervisor_boot: whpx, defender: windows, native_menu: mac, raw_disk: windows,
    vulkan: windows, windows_runtime: whpx, hosted_ipsw: whpx && host?.arch === 'amd64', tray: windows, fullscreen_hotkey: windows, webcam: windows,
  }
}

export function hostIsReady(caps: HostCapabilities, hasRuntime: boolean): boolean {
  if (caps.virtualization !== 'ready') return false
  if (caps.provider === 'apple_vz') return caps.runner === 'ready'
  return !caps.windows_runtime || hasRuntime
}
