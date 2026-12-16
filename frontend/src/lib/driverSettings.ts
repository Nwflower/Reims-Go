import type { DriverSummary, VMInfo } from '../types'
import { isHosted } from './endpoints'
import { vmRefKey } from './vmRef'

/** A driver schema describes possible keys. Only edit current VM values that
 * the driver actually returned, never schema defaults, secrets or app fields. */
export function editableDriverSettings(vm: VMInfo, driver?: DriverSummary) {
  const schema = driver?.settings_schema
  const data = vm.driver_data
  if (vm.state !== 'stopped' || !isHosted(vm.capabilities) || !vm.driver_id
    || driver?.id !== vm.driver_id || !schema?.properties || !data) return
  const values: Record<string, unknown> = {}
  const hidden: string[] = []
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
  if (!Object.keys(values).length) return
  return { key: vmRefKey(vm), name: vm.name, driverID: vm.driver_id, schema, values, hidden }
}

export type DriverSettings = NonNullable<ReturnType<typeof editableDriverSettings>>
