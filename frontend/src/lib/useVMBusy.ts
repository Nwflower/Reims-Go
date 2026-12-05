import { useRef, useState } from 'react'
import type { VMBusyAction } from '../types'

/**
 * The actions running on each VM, keyed by VM reference (driver and name) so
 * same-name VMs of different drivers never block each other. A VM runs one
 * action at a time; only a force stop may join another one.
 */
export function useVMBusy() {
  const [busy, setBusy] = useState<Record<string, VMBusyAction>>(() => Object.create(null))
  const running = useRef(new Map<string, Map<number, VMBusyAction>>())
  const nextToken = useRef(0)

  /** The VM's latest action, also ahead of the next render. */
  const current = (key: string): VMBusyAction | undefined => [...(running.current.get(key)?.values() ?? [])].at(-1)

  const sync = () => {
    const next: Record<string, VMBusyAction> = Object.create(null)
    for (const key of running.current.keys()) {
      const action = current(key)
      if (action) next[key] = action
    }
    setBusy(next)
  }

  /** Marks the VM busy; returns a token for `end`, or null when the action has to wait. */
  const begin = (key: string, action: VMBusyAction): number | null => {
    const ops = running.current.get(key) ?? new Map<number, VMBusyAction>()
    if (ops.size > 0 && (action !== 'forceStop' || [...ops.values()].includes('forceStop'))) return null
    const token = ++nextToken.current
    ops.set(token, action)
    running.current.set(key, ops)
    sync()
    return token
  }

  const end = (key: string, token: number) => {
    const ops = running.current.get(key)
    if (!ops?.delete(token)) return
    if (ops.size === 0) running.current.delete(key)
    sync()
  }

  return { busy, current, begin, end }
}
