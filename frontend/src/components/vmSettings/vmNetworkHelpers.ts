import type { VMNetworkSettings } from '../../types'

export type NetworkMode = 'off' | 'nat' | 'bridge'

export function networkUplink(state: VMNetworkSettings | null, preselect: boolean) {
  if (state?.uplink_guid || !preselect) return state?.uplink_guid || ''
  return state?.adapters?.find((a) => a.status === 'Up')?.guid || state?.adapters?.[0]?.guid || ''
}

export function networkControls({
  state, mode, uplink, running, disabled, custom, quick, planBlocked,
}: {
  state: VMNetworkSettings | null
  mode: NetworkMode
  uplink: string
  running: boolean
  disabled: boolean
  custom: boolean
  quick: boolean
  planBlocked: boolean
}) {
  const active = running || !!state?.running
  const canSwitchUplink = state?.mode === 'bridge' && mode === 'bridge' && !state.recovery_pending
  const locked = disabled || !state || custom
  const modeDisabled = locked || active
  const uplinkDisabled = locked || (active && !canSwitchUplink)
  const changed = !!state && !custom && (mode !== state.mode || (mode === 'bridge' && uplink !== state.uplink_guid))
  const canRepair = !locked && (quick
    ? !active && !!state?.recovery_pending
    : state?.mode === 'bridge' || !!state?.recovery_pending)
  const canApply = !uplinkDisabled && (changed || canRepair) && !planBlocked && (mode !== 'bridge' || !!uplink)
  return { active, locked, canSwitchUplink, changed, canRepair, modeDisabled, uplinkDisabled, canApply }
}
