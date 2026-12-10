import { normalizeResolution } from '../../lib/displayResolution'
import { parseMemoryGB } from '../../lib/format'
import type { DiskCache, HostReport, SetOpts, VMDetail } from '../../types'

const normPath = (s: string | undefined) => (s ?? '').replace(/\//g, '\\').toLowerCase()

/** Whether two values of a field mean the same thing to reims-ctl. */
export type SettingsField = Exclude<keyof SetOpts, 'name' | 'env'>

export function sameSettingsField(field: SettingsField, a: SetOpts[SettingsField], b: SetOpts[SettingsField]): boolean {
  switch (field) {
    case 'memory': return parseMemoryGB(a as string) === parseMemoryGB(b as string)
    case 'gpu': return normPath(a as string) === normPath(b as string)
    case 'resolution': return normalizeResolution(a as string) === normalizeResolution(b as string)
    case 'log_level':
    case 'extra_args':
    case 'audio_backend':
    case 'disk_cache':
    case 'guest_lang': return String(a ?? '').trim() === String(b ?? '').trim()
    default: return a === b
  }
}

export function settingsBaseline(detail: VMDetail, host: HostReport): SetOpts {
  // Match the stored ICD path to the host's spelling so the GPU card lights up.
  const icd = (host.gpus ?? []).find((g) => normPath(g.vulkan_icd) === normPath(detail.gpu))?.vulkan_icd
  return {
    name: detail.name,
    cpus: detail.cpus,
    memory: detail.memory,
    nested_virt: detail.nested_virt,
    graphics: detail.graphics,
    displays: detail.displays || 1,
    disk_controller: detail.disk_controller,
    disk_cache: (detail.disk_cache as DiskCache) || 'default',
    resolution: detail.resolution,
    auto_resolution: !!detail.auto_resolution,
    borderless: detail.borderless,
    lock_aspect_ratio: !!detail.lock_aspect_ratio,
    ...(detail.capture_supported ? { capture: detail.capture } : {}),
    gpu: icd ?? (detail.gpu || 'auto'),
    logs: detail.logs,
    log_level: detail.log_level,
    audio: detail.audio,
    audio_backend: detail.audio_backend || 'auto',
    network: detail.network,
    ssh_port: detail.ssh_port,
    stop_timeout: detail.stop_timeout,
    extra_args: detail.extra_args,
    guest_lang: detail.guest_lang || 'en-US:0',
  }
}
