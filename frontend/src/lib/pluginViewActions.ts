import type { SettingsSchema, ViewContribution } from '../types'

export interface PluginConfirmRequest {
  title?: string
  message: string
  confirmLabel?: string
  cancelLabel?: string
  danger?: boolean
}

export interface PluginFormRequest extends PluginConfirmRequest {
  title: string
  schema: SettingsSchema
  values: Record<string, unknown>
}

export interface PluginFormResult {
  confirmed: boolean
  values?: Record<string, unknown>
}

interface PluginViewActionHandlers {
  invoke(method: string, params: Record<string, unknown>): Promise<unknown>
  confirm(request: PluginConfirmRequest): Promise<boolean>
  showForm(request: PluginFormRequest): Promise<PluginFormResult>
  copy(text: string): Promise<void>
  setTitle(title: string): void
  setBadge(text: string, tone: string): void
  openView(view: ViewContribution, vm?: string): void
  close(): Promise<{ closed: boolean }>
  navigate(target: { page?: string; vm?: string }): void
  subscribe(events: string[]): void
  unsubscribe(events: string[]): void
}

/** Starting form values: request values, then defaults, then what SchemaForm shows for an unset field. */
export function initialFormValues(schema: SettingsSchema, values: Record<string, unknown>): Record<string, unknown> {
  const out: Record<string, unknown> = {}
  for (const [key, property] of Object.entries(schema.properties ?? {})) {
    if (property.default !== undefined && property.default !== null) out[key] = property.default
    else if (property.type === 'boolean') out[key] = false
    else if (property.enum && property.enum.length > 0) out[key] = property.enum[0]
    else if (property.type === 'integer' || property.type === 'number') {
      out[key] = Math.min(property.maximum ?? Infinity, Math.max(property.minimum ?? 0, 0))
    } else out[key] = ''
  }
  return { ...out, ...values }
}

/** Keys of required fields that are still empty. */
export function missingFormFields(schema: SettingsSchema, values: Record<string, unknown>): string[] {
  return Object.entries(schema.properties ?? {})
    .filter(([key, property]) => property.required && (values[key] === undefined || values[key] === null || values[key] === ''))
    .map(([key]) => key)
}

type PluginInvoke = PluginViewActionHandlers['invoke']

/** Tracks the tasks one page starts; closing the scope cancels the unfinished ones. */
export function createPluginTaskScope(call: PluginInvoke): { invoke: PluginInvoke; close: () => void } {
  const running = new Set<string>()
  let closed = false
  const cancel = async (id: string) => {
    const params = { id, status: 'canceled' }
    for (let attempt = 0; ; attempt++) {
      try {
        await call('task.finish', params)
        return
      } catch (error) {
        // Allow the host's one-second rate window to reset before retrying cleanup.
        if (attempt < 2 && /exceeded Host API rate limit/.test(String(error))) {
          await new Promise((resolve) => setTimeout(resolve, 1000))
          continue
        }
        console.warn('[plugin] cancel task of a closed page failed:', id, error)
        return
      }
    }
  }
  return {
    invoke: async (method, params) => {
      const result = await call(method, params)
      if (method === 'task.start') {
        const { id } = result as { id: string }
        if (closed) await cancel(id)
        else running.add(id)
      } else if (method === 'task.finish') {
        running.delete(String(params.id))
      }
      return result
    },
    close: () => {
      closed = true
      running.forEach(cancel)
      running.clear()
    },
  }
}

/** Executes view actions whose UI effect must run in the host window. */
export async function invokePluginViewAction(
  method: string,
  params: Record<string, unknown>,
  handlers: PluginViewActionHandlers,
): Promise<unknown> {
  if (method === 'ui.confirm') {
    const request = await handlers.invoke(method, params) as PluginConfirmRequest
    return { confirmed: await handlers.confirm(request) }
  }
  if (method === 'ui.showForm') {
    const request = await handlers.invoke(method, params) as PluginFormRequest
    return handlers.showForm(request)
  }
  if (method === 'ui.copy') {
    const request = await handlers.invoke(method, params) as { text: string }
    await handlers.copy(request.text)
    return { ok: true }
  }
  if (method === 'ui.setTitle') {
    const request = await handlers.invoke(method, params) as { title: string }
    handlers.setTitle(request.title)
    return request
  }
  if (method === 'ui.setBadge') {
    const request = await handlers.invoke(method, params) as { text: string; tone: string }
    handlers.setBadge(request.text, request.tone)
    return request
  }
  if (method === 'ui.openView') {
    const view = await handlers.invoke(method, params) as ViewContribution
    handlers.openView(view, typeof params.vm === 'string' ? params.vm : undefined)
    return { ok: true }
  }
  if (method === 'ui.close') {
    await handlers.invoke(method, params)
    return handlers.close()
  }
  if (method === 'ui.navigate') {
    const target = await handlers.invoke(method, params) as { page?: string; vm?: string }
    handlers.navigate(target)
    return { ok: true }
  }
  if (method === 'events.subscribe' || method === 'events.unsubscribe') {
    const result = await handlers.invoke(method, params) as { events: string[] }
    if (method === 'events.subscribe') handlers.subscribe(result.events)
    else handlers.unsubscribe(result.events)
    return result
  }
  return handlers.invoke(method, params)
}
