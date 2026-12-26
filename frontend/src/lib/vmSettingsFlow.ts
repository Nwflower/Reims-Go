import { isMacOSDriver } from './endpoints'
import { vmRefKey } from './vmRef'
import type { VMListItem } from '../types'

// Resolve a VM settings target reference against a live list: prefer exact
// composite key match, then fall back to legacy empty-driver macOS entries when
// prefixed with a macOS driver, or bare name when unprefixed.
export function resolveVMSettingsTarget(list: VMListItem[], ref: string): VMListItem | undefined {
  const hasDriverPrefix = ref.includes(':')
  const bareName = hasDriverPrefix ? ref.slice(ref.indexOf(':') + 1) : ref
  const prefixDriver = hasDriverPrefix ? ref.slice(0, ref.indexOf(':')) : undefined
  return list.find((v) => vmRefKey(v) === ref)
    ?? (hasDriverPrefix
      ? (isMacOSDriver(prefixDriver) ? list.find((v) => !v.driver_id && v.name === bareName) : undefined)
      : list.find((v) => v.name === bareName))
}

// Finalize a committed ApplyVMSettings call: if the modal switched to another
// VM mid-save (stale generation), still toast the saved VM's confirmation and
// refresh host state without closing the newly opened modal.
export function commitSettingsSaveOutcome(opts: {
  stale: boolean
  running: boolean
  immediate: boolean
  toastTitle: string
  onToast: (toast: { kind: 'ok'; title: string }) => void
  onHostChanged?: () => void
  onSaved: (immediate: boolean) => void
}): void {
  if (opts.stale) {
    opts.onToast({ kind: 'ok', title: opts.toastTitle })
    opts.onHostChanged?.()
    return
  }
  opts.onSaved(opts.immediate)
}

// Handle E_NETWORK_CREATE_BRIDGE_PENDING after CreateVM: always await refresh()
// before showing the toast so clicking Settings opens the newly created VM.
export async function handleBridgePendingCreateError(opts: {
  name: string
  refresh: () => Promise<unknown>
  openVMSettings: (ref: string) => void
  pushBridgePendingToast: (openSettings: () => void) => void
}): Promise<void> {
  await opts.refresh()
  opts.pushBridgePendingToast(() => opts.openVMSettings(`builtin.driver.reims-macos:${opts.name}`))
}
