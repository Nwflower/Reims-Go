import { useEffect, useState } from 'react'
import { parseAppError } from '../i18n'
import type { ParsedAppError } from '../i18n'
import type { VMNetworkPlan } from '../types'
import { api } from '../wails'

// A bridge needs its adapter and a plugin network its plugin before a plan is meaningful.
const needsUplink = (mode: string) => mode === 'bridge' || mode === 'provider'

export function useNetworkPlan(name: string, mode: string, uplink: string, enabled: boolean, refreshKey?: unknown) {
  const [plan, setPlan] = useState<VMNetworkPlan | null>(null)
  const [planning, setPlanning] = useState(false)
  const [planError, setPlanError] = useState<ParsedAppError | null>(null)
  const requestKey = JSON.stringify([name, mode, uplink, enabled, refreshKey])
  const [settledKey, setSettledKey] = useState('')

  useEffect(() => {
    setPlan(null)
    setPlanError(null)
    if (!enabled || !name || (needsUplink(mode) && !uplink)) {
      setPlanning(false)
      return
    }
    let active = true
    let inFlight = false
    let timer: ReturnType<typeof setTimeout> | undefined
    setPlanning(true)
    const refresh = async () => {
      if (!active || inFlight) return
      clearTimeout(timer)
      if (document.visibilityState === 'hidden') return
      inFlight = true
      let shouldPoll = false
      try {
        const next = await api.GetVMNetworkPlan(name, mode, uplink)
        if (!active) return
        setPlan(next)
        setPlanError(null)
        setSettledKey(requestKey)
        // 仅在 Npcap 尚未安装就绪时低频轮询等待安装向导完成；就绪后改由焦点/可见性事件按需刷新。
        shouldPoll = mode === 'bridge' && !next.npcap_installed
      } catch (err) {
        if (active) { setPlanError(parseAppError(err)); setSettledKey(requestKey) }
      } finally {
        inFlight = false
        if (active) {
          setPlanning(false)
          if (shouldPoll) timer = setTimeout(refresh, 8000)
        }
      }
    }
    const onVisible = () => { if (document.visibilityState === 'visible') void refresh() }
    window.addEventListener('focus', refresh)
    document.addEventListener('visibilitychange', onVisible)
    timer = setTimeout(refresh, 150)
    return () => {
      active = false
      clearTimeout(timer)
      window.removeEventListener('focus', refresh)
      document.removeEventListener('visibilitychange', onVisible)
    }
  }, [name, mode, uplink, enabled, refreshKey, requestKey])

  const current = settledKey === requestKey
  const pending = !!enabled && !!name && (!needsUplink(mode) || !!uplink) && (!current || planning)
  return { plan: current ? plan : null, planning: pending, planError: current ? planError : null }
}
