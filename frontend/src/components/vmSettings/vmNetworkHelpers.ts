import type { VMNetworkMode, VMNetworkSettings } from '../../types'

export type NetworkMode = VMNetworkMode

export function networkUplink(state: VMNetworkSettings | null, preselect: boolean) {
  if (state?.uplink_guid || !preselect) return state?.uplink_guid || ''
  return state?.adapters?.find((a) => a.status === 'Up')?.guid || state?.adapters?.[0]?.guid || ''
}

export function networkControls({
  state, mode, uplink, provider, running, disabled, custom, quick, planBlocked,
}: {
  state: VMNetworkSettings | null
  mode: NetworkMode
  uplink: string
  provider: string
  running: boolean
  disabled: boolean
  custom: boolean
  quick: boolean
  planBlocked: boolean
}) {
  const active = running || !!state?.running
  // A running VM keeps its mode; a bridge can change its adapter and a plugin network its plugin.
  const canSwitchUplink = state?.mode === mode && (mode === 'bridge' || mode === 'provider') && !state.recovery_pending
  const locked = disabled || !state || custom
  const modeDisabled = locked || active
  const uplinkDisabled = locked || (active && !canSwitchUplink)
  const changed = !!state && !custom && (mode !== state.mode ||
    (mode === 'bridge' && uplink !== state.uplink_guid) || (mode === 'provider' && provider !== state.provider))
  // A running plugin network that lost its plugin is repaired in place.
  const repairsProvider = !!state && state.mode === 'provider' && !state.ready
  const canRepair = !locked && (quick
    ? (!active && !!state?.recovery_pending) || repairsProvider
    : state?.mode === 'bridge' || state?.mode === 'provider' || !!state?.recovery_pending)
  const canApply = !uplinkDisabled && (changed || canRepair) && !planBlocked &&
    (mode !== 'bridge' || !!uplink) && (mode !== 'provider' || !!provider)
  return { active, locked, canSwitchUplink, changed, canRepair, modeDisabled, uplinkDisabled, canApply }
}
