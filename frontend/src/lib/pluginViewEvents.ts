type PluginHostEvent = 'vm.stateChanged' | 'task.updated'
type PluginHostEventListener = (event: PluginHostEvent, data: unknown) => void

const listeners = new Set<PluginHostEventListener>()

export function publishPluginHostEvent(event: PluginHostEvent, data: unknown): void {
  for (const listener of [...listeners]) {
    try {
      listener(event, data)
    } catch (error) {
      console.warn('[plugin] could not deliver host event:', event, error)
    }
  }
}

export function subscribePluginHostEvents(listener: PluginHostEventListener): () => void {
  listeners.add(listener)
  return () => { listeners.delete(listener) }
}
