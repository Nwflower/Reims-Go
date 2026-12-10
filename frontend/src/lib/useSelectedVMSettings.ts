import { useEffectEvent, useLayoutEffect, useState } from 'react'
import type { AppState, VMDetail, VMListItem } from '../types'
import { api } from '../wails'
import { isMacOSDriver } from './endpoints'
import { vmRefKey } from './vmRef'

export function useSelectedVMSettings(
  selected: string,
  vm: VMListItem | undefined,
  transition: string | undefined,
  detailRevision: number,
  state: AppState | null,
  onSettingsLoadError: (error: unknown) => void,
) {
  const [loaded, setLoaded] = useState<{ key: string; detail: VMDetail | null; stale: boolean } | null>(null)
  const [target, setTarget] = useState<{ key: string; waiting: boolean } | null>(null)
  const key = vm && isMacOSDriver(vm.driver_id) ? vmRefKey(vm) : null
  const name = vm?.name
  const current = loaded?.key === key ? loaded : null
  const detail = current?.detail ?? null
  const detailStale = current?.stale ?? false
  const effectiveState = transition ?? vm?.state ?? ''
  const editable = key !== null && !['suspended', 'suspending', 'resuming'].includes(effectiveState)
  const showSettings = editable && target?.key === key && !target.waiting && detail !== null

  useLayoutEffect(() => {
    if (target && (vm ? target.key !== key || !editable : target.key !== selected)) setTarget(null)
  }, [target, vm, key, editable, selected])

  const completeOpening = useEffectEvent((requestKey: string, result: { error: unknown } | null) => {
    if (target?.key !== requestKey || !target.waiting || !editable) return
    setTarget(result ? null : { key: requestKey, waiting: false })
    if (result) onSettingsLoadError(result.error)
  })

  useLayoutEffect(() => {
    setLoaded((current) => current?.key === key ? current : null)
    if (key === null || name === undefined) return
    let live = true
    api.GetVMDetail(name).then((value) => {
      if (!live) return
      if (value.name !== name) throw new Error('VM detail name differs from request')
      setLoaded({ key, detail: value, stale: false })
      completeOpening(key, null)
    }).catch((error) => {
      if (!live) return
      console.warn('[app] GetVMDetail failed:', name, error)
      setLoaded((current) => ({ key, detail: current?.key === key ? current.detail : null, stale: true }))
      completeOpening(key, { error })
    })
    return () => { live = false }
  }, [key, name, vm?.state, transition, detailRevision, state?.active_runtime?.commit, state?.runtime_capture_supported])

  const openSettings = () => {
    if (!editable || !detail || detailStale || target?.waiting) return false
    setTarget({ key, waiting: false })
    return true
  }

  const requestSettings = (key: string) => setTarget({ key, waiting: true })
  const closeSettings = () => setTarget(null)
  return { detail, detailStale, effectiveState, showSettings, openSettings, requestSettings, closeSettings }
}
