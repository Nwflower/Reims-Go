import type { host } from '../../wailsjs/go/models'

type Status = 'unsupported' | 'not_ready' | 'probing' | 'failed' | 'ready' | 'authorization_required'
export type UpdateMode = 'automatic' | 'manual' | 'unavailable'
type HostProvider = 'whpx' | 'apple_vz' | 'kvm' | 'none'

export type HostCapabilities = Omit<
  host.Capabilities,
  'provider' | 'virtualization' | 'runner' | 'update' | 'credentials' | 'native_title_bar' | 'portable_runtime' | 'packet_uplink' | 'convertValues'
> & {
  provider: HostProvider
  virtualization: Status
  runner: Status
  update: UpdateMode
  credentials: 'keychain' | 'dpapi' | 'secret_service' | 'unsupported'
  native_title_bar: boolean
  portable_runtime: boolean
  packet_uplink: boolean
}

type PartialCapabilities = Omit<HostCapabilities, 'native_title_bar' | 'portable_runtime' | 'packet_uplink'> & {
  native_title_bar?: boolean
  portable_runtime?: boolean
  packet_uplink?: boolean
}

export type HostPlatform = Pick<host.Report, 'os' | 'arch' | 'apple_virtualization'> & {
  capabilities?: PartialCapabilities
  whpx?: string
  kvm?: string
}

function isLinuxX64(host?: HostPlatform): boolean {
  if (host) return host.os === 'linux' && host.arch === 'amd64'
  return typeof navigator !== 'undefined' && /linux/i.test(navigator.platform) && !/android/i.test(navigator.userAgent)
}

function normalizeCapabilities(caps: PartialCapabilities, host?: HostPlatform): HostCapabilities {
  return {
    ...caps,
    native_title_bar: caps.native_title_bar ?? (caps.native_menu || host?.os === 'linux'),
    portable_runtime: caps.portable_runtime ?? (caps.windows_runtime || caps.provider === 'kvm' || isLinuxX64(host)),
    packet_uplink: caps.packet_uplink ?? (caps.provider === 'whpx' || host?.os === 'windows'),
  }
}

// The only compatibility path for older reports without host capabilities.
export function hostCapabilities(host?: HostPlatform): HostCapabilities {
  if (host?.capabilities) return normalizeCapabilities(host.capabilities, host)
  const windows = host?.os === 'windows'
  const whpx = windows && host?.arch !== 'arm64' && host?.whpx !== 'unsupported'
  const mac = host ? host.os === 'darwin' : typeof navigator !== 'undefined' && navigator.platform.startsWith('Mac')
  const linux = host ? host.os === 'linux' : typeof navigator !== 'undefined' && /linux/i.test(navigator.platform)
  const native = mac && host?.arch === 'arm64'
  const kvm = isLinuxX64(host)
  const ready = native
    ? host?.apple_virtualization?.ready
    : whpx
      ? host?.whpx === 'ready'
      : kvm && host?.kvm === 'ready'
  const provider: HostProvider = native ? 'apple_vz' : windows ? 'whpx' : kvm ? 'kvm' : 'none'
  const kvmProbing = kvm && (!host?.kvm || host.kvm === 'probing')
  return {
    provider,
    virtualization: ready ? 'ready' : kvmProbing ? 'probing' : native || whpx || kvm ? 'not_ready' : 'unsupported',
    runner: native ? (ready ? 'ready' : 'not_ready') : kvm ? 'probing' : 'unsupported',
    update: windows ? 'automatic' : mac || linux ? 'manual' : 'unavailable',
    credentials: windows ? 'dpapi' : mac ? 'keychain' : linux ? 'secret_service' : 'unsupported',
    cpu_affinity: windows,
    performance_cores: windows,
    processor_scheduling: windows,
    hypervisor_boot: whpx,
    defender: windows,
    native_menu: mac,
    native_title_bar: mac || linux,
    raw_disk: windows,
    vulkan: windows || kvm,
    windows_runtime: whpx,
    portable_runtime: whpx || kvm,
    hosted_ipsw: whpx && host?.arch === 'amd64',
    tray: windows,
    fullscreen_hotkey: windows,
    packet_uplink: windows,
  }
}

export function needsPortableRuntime(caps: HostCapabilities): boolean {
  return caps.portable_runtime || caps.windows_runtime
}

export function hostIsReady(caps: HostCapabilities, hasRuntime: boolean): boolean {
  if (caps.virtualization !== 'ready') return false
  if (caps.provider === 'apple_vz') return caps.runner === 'ready'
  return !needsPortableRuntime(caps) || hasRuntime
}
