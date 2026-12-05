import { useEffect, useRef } from 'react'
import type { Task, VMListItem } from '../types'
import { publishPluginHostEvent } from './pluginViewEvents'
import { emitThemeEvent } from './themeEngine'
import { vmRefKey } from './vmRef'

interface Options {
  view: string
  selectedVM: string
  vms: VMListItem[]
  transitions: Record<string, string> | undefined
  tasks: Record<string, Task>
}

/**
 * UI SDK event stream (ui-contract UI_CONTRACT_SDK_EVENTS). emitThemeEvent is
 * a no-op unless an interactive theme is loaded; payloads carry no paths.
 */
export function useThemeEvents({ view, selectedVM, vms, transitions, tasks }: Options) {
  useEffect(() => {
    emitThemeEvent('view.changed', { view, vm: selectedVM })
  }, [view, selectedVM])

  const vmStatesRef = useRef<Record<string, string> | null>(null)
  useEffect(() => {
    const next: Record<string, string> = {}
    for (const v of vms) next[vmRefKey(v)] = transitions?.[vmRefKey(v)] ?? v.state
    const prev = vmStatesRef.current
    vmStatesRef.current = next
    if (!prev) return
    for (const v of vms) {
      const key = vmRefKey(v)
      if (prev[key] !== undefined && prev[key] !== next[key]) {
        const payload = { vm: key, name: v.name, driver: v.driver_id ?? '', from: prev[key], to: next[key] }
        emitThemeEvent('vm.stateChanged', payload)
        publishPluginHostEvent('vm.stateChanged', payload)
      }
    }
  }, [vms, transitions])
  const taskStatesRef = useRef<Record<string, { status: string; percent: number }> | null>(null)
  useEffect(() => {
    const prev = taskStatesRef.current
    const next: Record<string, { status: string; percent: number }> = {}
    for (const t of Object.values(tasks)) next[t.id] = { status: t.status, percent: t.percent }
    taskStatesRef.current = next
    if (!prev) return
    for (const t of Object.values(tasks)) {
      const was = prev[t.id]
      const info = { id: t.id, kind: t.kind, vm: t.vm ?? '', percent: t.percent }
      if (!was && t.status === 'running') emitThemeEvent('task.started', info)
      else if (was?.status === 'running' && t.status === 'running' && was.percent !== t.percent) emitThemeEvent('task.progress', info)
      if ((!was || was.status === 'running') && t.status !== 'running') emitThemeEvent('task.finished', { ...info, status: t.status })
    }
  }, [tasks])
}
