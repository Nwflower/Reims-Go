import { useEffect, useState } from 'react'
import { parseAppError } from '../i18n'
import type { ParsedAppError } from '../i18n'
import type { VMNetworkPlan } from '../types'
import { api } from '../wails'

export function useNetworkPlan(name: string, mode: string, uplink: string, enabled: boolean, refreshKey?: unknown, backend = '') {
  const [plan, setPlan] = useState<VMNetworkPlan | null>(null)
  const [planning, setPlanning] = useState(false)
  const [planError, setPlanError] = useState<ParsedAppError | null>(null)

  useEffect(() => {
    setPlan(null)
    setPlanError(null)
    if (!enabled || !name || (mode === 'bridge' && !uplink)) {
      setPlanning(false)
      return
    }
    let active = true
    let timer: ReturnType<typeof setTimeout> | undefined
    setPlanning(true)
    const refresh = async () => {
      try {
        const next = await api.GetVMNetworkPlanForBackend(name, mode, uplink, backend)
        if (!active) return
        setPlan(next)
        setPlanError(null)
        if (next.migration_required && next.running_vms.length > 0) timer = setTimeout(refresh, 2500)
      } catch (err) {
        if (active) setPlanError(parseAppError(err))
      } finally {
        if (active) setPlanning(false)
      }
    }
    timer = setTimeout(refresh, 150)
    return () => { active = false; clearTimeout(timer) }
  }, [name, mode, uplink, enabled, refreshKey, backend])

  return { plan, planning, planError, migrationBlocked: !!plan?.migration_required && plan.running_vms.length > 0 }
}
