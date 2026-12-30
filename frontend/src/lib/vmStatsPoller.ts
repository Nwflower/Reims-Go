import { VMStats } from '../types'
import { api } from '../wails'

// Shared VM stats poller, keyed by VMRef so same-name VMs never share samples.
const RUNNING_MS = 3000
const STOPPED_MS = 30000

interface Entry {
  subs: Set<(s: VMStats) => void>
  running: boolean
  last: VMStats | null
  timer?: number
  inFlight: boolean
  resample: boolean
}

const entries = new Map<string, Entry>()
const statsKey = (driverID: string, name: string) => `${driverID}:${name}`

async function sample(key: string, driverID: string, name: string, entry: Entry, invalidate = false) {
  if (entries.get(key) !== entry || !entry.subs.size) return
  if (entry.inFlight) {
    // Subscribers and timer ticks share the current read. An explicit change
    // invalidates that response and schedules a single post-change sample.
    entry.resample ||= invalidate
    return
  }
  entry.inFlight = true
  try {
    const stats = await api.GetVMStats(driverID, name)
    if (entry.resample || entries.get(key) !== entry) return
    entry.last = stats
    entry.subs.forEach((f) => f(stats))
  } catch (e) {
    console.warn('[vmStats] GetVMStats failed:', key, e)
  } finally {
    entry.inFlight = false
    if (entry.resample && entries.get(key) === entry) {
      entry.resample = false
      void sample(key, driverID, name, entry)
    }
  }
}

function schedule(key: string, driverID: string, name: string, e: Entry) {
  if (e.timer) window.clearInterval(e.timer)
  e.timer = undefined
  if (document.hidden || e.subs.size === 0) return
  e.timer = window.setInterval(() => sample(key, driverID, name, e), e.running ? RUNNING_MS : STOPPED_MS)
}

if (typeof document !== 'undefined') {
  document.addEventListener('visibilitychange', () => {
    entries.forEach((e, key) => {
      const split = key.indexOf(':')
      const driverID = key.slice(0, split)
      const name = key.slice(split + 1)
      if (!document.hidden && e.subs.size > 0) sample(key, driverID, name, e)
      schedule(key, driverID, name, e)
    })
  })
}

/** Latest stats seen for a VM, without subscribing (e.g. when a dialog opens). */
export function latestVMStats(driverID: string, name: string | undefined | null): VMStats | null {
  return name ? entries.get(statsKey(driverID, name))?.last ?? null : null
}

/** Immediately patch cached stats (if any) and re-sample a VM's stats. */
export function refreshVMStats(driverID: string, name: string, patch?: Partial<VMStats>) {
  const key = statsKey(driverID, name)
  const e = entries.get(key)
  if (!e) return
  if (patch && e.last) {
    e.last = { ...e.last, ...patch }
    e.subs.forEach((f) => f(e.last!))
  }
  sample(key, driverID, name, e, true)
}

/** Re-sample all currently subscribed VMs (e.g. after a tray-triggered state change). */
export function refreshSubscribedVMStats() {
  entries.forEach((e, key) => {
    if (e.subs.size === 0) return
    const split = key.indexOf(':')
    sample(key, key.slice(0, split), key.slice(split + 1), e, true)
  })
}

export function subscribeVMStats(driverID: string, name: string, running: boolean, sub: (s: VMStats) => void) {
  const key = statsKey(driverID, name)
  let entry = entries.get(key)
  if (!entry) {
    entry = { subs: new Set(), running, last: null, inFlight: false, resample: false }
    entries.set(key, entry)
  }
  const changed = entry.running !== running
  entry.running = running
  entry.subs.add(sub)
  sample(key, driverID, name, entry, changed)
  if (changed || entry.subs.size === 1) schedule(key, driverID, name, entry)
  return () => {
    if (!entry.subs.delete(sub) || entry.subs.size) return
    if (entry.timer !== undefined) window.clearInterval(entry.timer)
    entry.timer = undefined
    if (entries.get(key) === entry) entries.delete(key)
  }
}
