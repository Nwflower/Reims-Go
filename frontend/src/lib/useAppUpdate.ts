import { useCallback, useEffect, useRef, useState } from 'react'
import type { AppUpdateInfo, Task } from '../types'
import { api } from '../wails'

import type { UpdateMode } from './hostCapabilities'
import { updatePhase, visibleRelease } from './updatePolicy'

const CHECK_EVERY_MS = 6 * 60 * 60 * 1000
const DISMISSED_KEY = 'reims-go-update-dismissed'

interface Options {
  /** Checks start once the app is up. */
  mode: UpdateMode
  channel?: string
  tasks: Record<string, Task>
  runningVMCount: number
  onError: (e: unknown) => void
}

/**
 * The in-app update: one task per release, whose state drives the sidebar
 * capsule and the About page alike.
 */
export function useAppUpdate({ mode, channel, tasks, runningVMCount, onError }: Options) {
  // A dev-channel query may legitimately return a stable release. Track
  // which channel requested the result independently from its release tag.
  const [result, setResult] = useState<{ requested: string; info: AppUpdateInfo } | null>(null)
  const current = channel || 'stable'
  const info = visibleRelease(mode, result?.requested === current ? result.info : null)
  const [dismissed, setDismissed] = useState<string>(() => {
    try { return localStorage.getItem(DISMISSED_KEY) ?? '' } catch { return '' }
  })
  const [confirming, setConfirming] = useState(false)
  const [installing, setInstalling] = useState(false)
  const reqSeqRef = useRef(0)

  // Manual, periodic and channel-change requests share a generation.
  const check = useCallback(async (force: boolean, requested = current) => {
    if (mode === 'unavailable') return
    const seq = ++reqSeqRef.current
    try {
      const next = await api.CheckAppUpdate(force)
      if (reqSeqRef.current === seq) setResult({ requested, info: next })
    } catch (e) {
      if (reqSeqRef.current === seq) throw e
    }
  }, [mode, current])

  const checkRef = useRef(check)
  checkRef.current = check
  useEffect(() => {
    if (mode === 'unavailable') return
    const poll = () => checkRef.current(false).catch((e) => console.warn('[app] CheckAppUpdate failed:', e))
    void poll()
    const id = window.setInterval(poll, CHECK_EVERY_MS)
    return () => { ++reqSeqRef.current; window.clearInterval(id) }
  }, [mode])

  const task = mode === 'automatic' && info?.has_update
    ? Object.values(tasks)
      .filter((x) => x.kind === 'app-update' && x.subject === info.latest)
      .sort((a, b) => b.updated_at - a.updated_at)[0] ?? null
    : null
  const phase = updatePhase(mode, info, task)

  const dismiss = () => {
    if (!info) return
    setDismissed(info.latest)
    try { localStorage.setItem(DISMISSED_KEY, info.latest) } catch (e) { console.warn('[app] persist dismissed update failed:', e) }
  }

  /** Forgets a dismissed release and asks again, e.g. after the update channel changed. */
  const recheck = async (requested: string) => {
    setResult(null)
    setDismissed('')
    try { localStorage.removeItem(DISMISSED_KEY) } catch (e) { console.warn('[app] clear dismissed update failed:', e) }
    await check(false, requested)
  }

  const download = () => {
    if (mode === 'automatic') api.DownloadAppUpdate().catch(onError)
    if (mode === 'manual' && info?.download_url) api.OpenURL(info.download_url).catch(onError)
  }
  const confirmInstall = () => {
    setConfirming(false)
    if (mode !== 'automatic') return
    setInstalling(true)
    api.InstallAppUpdate().catch((e) => {
      setInstalling(false)
      onError(e)
    })
  }
  // Restarting leaves VMs running but pauses the host-guest bridges: say so first.
  const install = () => {
    if (mode !== 'automatic') return
    if (runningVMCount > 0) setConfirming(true)
    else confirmInstall()
  }

  return {
    info, check, task, phase, installing, confirming,
    shown: phase !== 'none' && !((phase === 'available' || phase === 'manual') && dismissed === info?.latest),
    dismiss, recheck, download, install, confirmInstall, cancelInstall: () => setConfirming(false),
  }
}
