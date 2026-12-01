import { parseAppError } from '../i18n'
import type { VMKeymapPreset, VMKeymapStatus, VMKeymapUpdate } from '../types'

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
  const writes = new Set<string>()
  const revisions = new Map<string, number>()

  return {
    initial(name: string): KeymapState {
      return { keymap: null, error: '', busy: writes.has(name) }
    },
    watch(name: string) {
      let active = true
      let pending = false
      return {
        async refresh() {
          if (!active || pending || writes.has(name)) return
          const revision = revisions.get(name)
          const current = () => active && activeVM() === name && revision === revisions.get(name)
          pending = true
          try {
            const keymap = await api.GetVMKeymap(name)
            if (current()) update({ keymap, error: '' })
          } catch (error) {
            if (current()) update({ error: parseAppError(error).summary })
          } finally {
            pending = false
          }
        },
        stop() { active = false },
      }
    },
    async write(name: string, request: VMKeymapUpdate) {
      if (writes.has(name)) return
      revisions.set(name, (revisions.get(name) ?? 0) + 1)
      writes.add(name)
      update({ busy: true, error: '' })
      try {
        const keymap = await api.SetVMKeymap(name, request)
        if (activeVM() === name) update({ keymap })
      } catch (error) {
        if (activeVM() === name) update({ error: parseAppError(error).summary })
      } finally {
        writes.delete(name)
        if (activeVM() === name) update({ busy: false })
      }
    },
  }
}
