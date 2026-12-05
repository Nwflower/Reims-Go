import { useEffect, useLayoutEffect, useRef } from 'react'
import { hasVisibleDialog } from '../lib/dialogState'
import { runMenuCommand, type TitleMenuProps } from '../lib/titleMenu'
import { useVMStats } from '../lib/vmStats'
import { api, events } from '../wails'
import { buildNativeMenu, resolveMenuClick, type MenuClick, type NativeMenuState } from './applicationMenuModel'

// Use distinct tokens across snapshots, also across renderer reloads while
// the old native menu is still installed. A click must never be retargeted.
let nextToken = 1 + Math.floor(Math.random() * 0x20000000)

export function ApplicationMenu({ props, state, onReady }: {
  props: TitleMenuProps
  state: NativeMenuState
  onReady: (ready: boolean) => void
}) {
  const { vm } = props
  const running = vm?.state === 'running'
  const stats = useVMStats(vm?.driver_id ?? '', running && vm.features.fullscreen && vm.graphics !== 'vmware-svga' ? vm.name : null, running)
  const { groups, scope, commands } = buildNativeMenu(props, state, stats?.running ? stats.window_fullscreen : undefined)
  const key = JSON.stringify([scope, groups])
  const latest = useRef({ props, scope, groups, commands })
  const installed = useRef(new Map<number, MenuClick>())
  useLayoutEffect(() => { latest.current = { props, scope, groups, commands } })

  useEffect(() => events.onApplicationMenuCommand((token) => {
    const entry = installed.current.get(token)
    const current = latest.current
    if (!entry || hasVisibleDialog()) return
    const command = resolveMenuClick(entry, current.scope, current.commands)
    if (command) runMenuCommand(current.props, command)
  }), [])

  useEffect(() => {
    let canceled = false
    let retry: number | undefined
    const publish = (attempt: number) => {
      const { groups, scope } = latest.current
      const active = new Map<number, MenuClick>()
      const payload = groups.map((group) => ({
        label: group.label,
        rows: group.rows.map(({ command, ...row }) => {
          if (!command) return row
          const token = nextToken++
          active.set(token, { scope, command })
          return { ...row, token }
        }),
      }))
      installed.current = active
      api.SyncApplicationMenu(JSON.stringify(payload)).then(() => {
        if (!canceled) onReady(true)
      }).catch((error) => {
        if (canceled) return
        if (attempt < 2) {
          retry = window.setTimeout(() => publish(attempt + 1), 250)
          return
        }
        installed.current.clear()
        onReady(false)
        console.warn('[app] Could not update the macOS application menu:', error)
      })
    }
    publish(0)
    return () => {
      canceled = true
      window.clearTimeout(retry)
    }
  }, [key, onReady])
  return null
}
