import type { AppState } from '../types'
import { hostCapabilities } from './hostCapabilities'

interface HostAdviceFlags {
  virtualization: boolean
  processorScheduling: boolean
  defenderExclusion: boolean
  dataRootPath: string
}

/** Shared predicate for actionable host recommendations (HostView list + Sidebar/CommandPalette badge). */
export function getHostAdviceFlags(state: AppState | null | undefined, hostReady: boolean): HostAdviceFlags {
  if (!state || state.host.probing) {
    return { virtualization: false, processorScheduling: false, defenderExclusion: false, dataRootPath: '' }
  }
  const { host, config } = state
  const caps = hostCapabilities(host)
  let virtIssue = false
  switch (caps.provider) {
    case 'apple_vz':
      virtIssue = !hostReady && caps.runner !== 'probing'
      break
    case 'whpx':
      virtIssue = host.pending_hypervisor_boot === 'auto' || host.pending_hypervisor_boot === 'off' || caps.virtualization !== 'ready'
      break
    case 'kvm':
      virtIssue = caps.virtualization !== 'ready' && caps.virtualization !== 'probing'
      break
    case 'none':
      break
    default: {
      const exhaustive: never = caps.provider
      virtIssue = exhaustive
    }
  }
  const opts = state.optimizations ?? []
  const defenderOpt = opts.find((o) => o.id === 'defender_exclusion')
    ?? opts.find((o) => o.id === 'defender')
  const defenderExcluded = defenderOpt
    ? (defenderOpt.status === 'auto' || defenderOpt.status === 'unavailable' || !defenderOpt.supported)
    : false
  const dataRootPath = config?.data_root || host.data_root || ''
  return {
    virtualization: virtIssue,
    processorScheduling: caps.processor_scheduling && !!host.processor_scheduling && host.processor_scheduling !== 'background',
    defenderExclusion: caps.defender && !!host.defender_realtime_active && !defenderExcluded && !!dataRootPath,
    dataRootPath,
  }
}

/** Counts actionable host health recommendations shown in HostView and the sidebar badge. */
export function countHostAdvice(state: AppState | null | undefined, hostReady: boolean): number {
  const f = getHostAdviceFlags(state, hostReady)
  return Number(f.virtualization) + Number(f.processorScheduling) + Number(f.defenderExclusion)
}
