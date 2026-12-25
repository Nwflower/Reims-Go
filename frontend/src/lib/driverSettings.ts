import type { DriverSummary, SettingsSchema, VMInfo } from '../types'
import { isHosted } from './endpoints'
import { vmRefKey } from './vmRef'

export interface DriverSettings {
  key: string
  name: string
  driverID: string
  schema?: SettingsSchema
  values: Record<string, unknown>
  hidden: string[]
  canEditDriver: boolean
  running: boolean
}

/** Build the unified settings descriptor for any non-macOS VM:
 * driver hardware options (editable when hosted and stopped) plus VM-scoped
 * plugin settings (always available, even while running or on external drivers). */
export function editableDriverSettings(vm: VMInfo, driver?: DriverSummary): DriverSettings | undefined {
  if (!vm.driver_id) return
  const schema = driver?.id === vm.driver_id ? driver.settings_schema : undefined
  const data = vm.driver_data
  const values: Record<string, unknown> = {}
  const hidden: string[] = []
  if (schema?.properties && data) {
    const order = schema['x-order']
    for (const [key, prop] of Object.entries(schema.properties)) {
      const scope = prop['x-scope'] || schema['x-scope']
      const value = data[key]
      const valid = prop.type === 'integer' ? Number.isSafeInteger(value)
        : prop.type === 'number' ? Number.isFinite(value)
          : (prop.type === 'string' || prop.type === 'boolean') && typeof value === prop.type
      if (!valid || !Object.hasOwn(data, key) || ['__proto__', 'constructor', 'prototype'].includes(key)
        || prop['x-secret'] || (scope !== 'vm' && scope !== 'both') || (order?.length && !order.includes(key))
        || (prop.enum?.length && !prop.enum.includes(value))) {
        hidden.push(key)
        continue
      }
      values[key] = value
    }
  }
  const hasDriverFields = Object.keys(values).length > 0
  const running = vm.state !== 'stopped'
  return {
    key: vmRefKey(vm),
    name: vm.name,
    driverID: vm.driver_id,
    schema: hasDriverFields ? schema : undefined,
    values,
    hidden,
    canEditDriver: !running && isHosted(vm.capabilities) && hasDriverFields,
    running,
  }
}
