import { useEffect, useState } from 'react'
import type { DriverSummary, VMInfo, VMListItem } from '../types'
import { api } from '../wails'
import { editableDriverSettings, type DriverSettings } from './driverSettings'
import { isHosted, liveVMInfo } from './endpoints'

export function useDriverDetails(vm: VMListItem | undefined, state: string, revision: number) {
  const [loaded, setLoaded] = useState<VMInfo | null>(null)
  const [editing, setEditing] = useState<DriverSettings>()
  const [driver, setDriver] = useState<DriverSummary>()
  const name = vm?.name
  const id = vm?.driver_id
  const hosted = isHosted(vm?.capabilities)
  useEffect(() => { setEditing(undefined) }, [id, name, state])
  useEffect(() => {
    setLoaded((old) => old?.driver_id === id && old?.name === name ? old : null)
    if (!id || !name) return
    let live = true
    api.GetVMInfo(id, name)
      .then((info) => { if (live) setLoaded(info) })
      .catch((e) => {
        if (live) setLoaded(null)
        console.warn('[app] GetVMInfo failed:', name, e)
      })
    return () => { live = false }
  }, [id, name, state, revision])
  useEffect(() => {
    setDriver(undefined)
    if (!id || !hosted) return
    let live = true
    api.ListDrivers()
      .then((list) => { if (live) setDriver(list?.find((d) => d.id === id)) })
      .catch((e) => console.warn('[app] ListDrivers failed:', e))
    return () => { live = false }
  }, [id, hosted, revision])

  const vmInfo = vm ? liveVMInfo(vm, loaded) : null
  const driverSettings = vmInfo && state === 'stopped' ? editableDriverSettings(vmInfo, driver) : undefined
  const logMode = !vmInfo || !loaded || loaded.driver_id !== id || loaded.name !== name
    ? 'app' : vmInfo.driver_data?.serial_log === false ? 'driver' : 'serial'
  const activeSettings = editing && editing.driverID === id && editing.name === name && state === 'stopped' ? editing : undefined
  return { vmInfo, driverSettings, activeSettings, setEditing, logMode } as const
}
