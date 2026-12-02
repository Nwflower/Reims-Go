import type { VMKeymapPreset, VMKeymapStatus, VMKeymapUpdate } from '../types'
import { createVMSettingRequests } from './vmSettingRequests'

type KeymapAPI = {
  GetVMKeymap(name: string): Promise<VMKeymapStatus>
  SetVMKeymap(name: string, request: VMKeymapUpdate): Promise<VMKeymapStatus>
}

export type KeymapState = { keymap: VMKeymapStatus | null; error: string; busy: boolean }

export function keymapPresetUpdate(current: VMKeymapStatus, preset: VMKeymapPreset): VMKeymapUpdate | undefined {
  if (preset === current.preset) return undefined
  return { preset, bindings: preset === 'custom' && current.preset !== 'off' ? current.bindings : {} }
}

export function createKeymapRequests(api: KeymapAPI, activeVM: () => string, update: (patch: Partial<KeymapState>) => void) {
  const requests = createVMSettingRequests<VMKeymapStatus>(activeVM, ({ value, ...patch }) => {
    update(value === undefined ? patch : { ...patch, keymap: value })
  })

  return {
    initial(name: string): KeymapState {
      return { keymap: null, error: '', busy: requests.isWriting(name) }
    },
    watch(name: string) {
      return requests.watch(name, () => api.GetVMKeymap(name))
    },
    write(name: string, request: VMKeymapUpdate) {
      return requests.write(name, () => api.SetVMKeymap(name, request))
    },
  }
}
