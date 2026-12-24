import { useEffect, useState } from 'react'
import '../i18n/domains/settings.gen'
import { parseAppError, t } from '../i18n'
import type { I18nKey, ParsedAppError } from '../i18n'
import type { Locale, VMNetworkMode, VMNetworkSettings as NetworkState } from '../types'
import { useNetworkPlan } from '../lib/useNetworkPlan'
import { defaultProvider, networkUplink, offersProviderMode, providerOptions } from '../lib/networkMode'
import { NpcapDependency } from './NpcapDependency'
import { NetworkErrorNotice } from './NetworkErrorNotice'
import { Button } from '../ui/controls'
import { Segmented, SetGroup, SetRow, SetValue } from '../ui/settings'
import { api } from '../wails'

type Mode = VMNetworkMode

export function VMNetworkSettings({ name, locale, running, disabled, stagedDirty, onBusy, onSaved }: {
  name: string
  locale: Locale
  running: boolean
  disabled: boolean
  stagedDirty: boolean
  onBusy: (busy: boolean) => void
  onSaved: () => void
}) {
  const tr = (key: I18nKey, vars?: Record<string, string | number>) => t(locale, key, vars)
  const [state, setState] = useState<NetworkState | null>(null)
  const [mode, setMode] = useState<Mode>('nat')
  const [uplink, setUplink] = useState('')
  const [provider, setProvider] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<ParsedAppError | null>(null)
  const [dependencyRefresh, setDependencyRefresh] = useState(0)
  const { plan, planning, planError } = useNetworkPlan(name, mode, networkUplink(mode, uplink, provider), !!state, `${dependencyRefresh}:${locale}`)

  const adopt = (next: NetworkState) => {
    setState(next)
    setDependencyRefresh((value) => value + 1)
    if (next.mode !== 'custom') setMode(next.mode as Mode)
    setUplink(next.uplink_guid)
    setProvider(defaultProvider(next))
  }

  useEffect(() => {
    let active = true
    setState(null)
    setError(null)
    api.GetVMNetworkSettings(name).then((next) => {
      if (active) adopt(next)
    }).catch((err) => { if (active) setError(parseAppError(err)) })
    return () => { active = false }
  }, [name, running, locale])


  const apply = async () => {
    if (!state || busy || disabled || stagedDirty || planning || planError || (active && !canSwitchRunning)) return
    setBusy(true)
    onBusy(true)
    setError(null)
    try {
      adopt(await api.ApplyVMNetwork(name, mode, networkUplink(mode, uplink, provider)))
      onSaved()
    } catch (err) {
      setError(parseAppError(err))
      // 失败后读取实际状态；回滚未完成时保留修复入口。
      try {
        adopt(await api.GetVMNetworkSettings(name))
      } catch (refreshError) {
        console.warn('[network] refresh settings after apply failure:', refreshError)
      }
    } finally {
      setBusy(false)
      onBusy(false)
    }
  }

  const locked = disabled || busy || !state
  const active = running || !!state?.running
  // A running VM keeps its mode; a bridge can change its adapter and a plugin network its plugin.
  const canSwitchRunning = state?.mode === mode && (mode === 'bridge' || mode === 'provider') && !state.recovery_pending
  const changed = state && (mode !== state.mode ||
    (mode === 'bridge' && uplink !== state.uplink_guid) ||
    (mode === 'provider' && provider !== state.provider))
  const canRepair = state && (state.mode === 'bridge' || state.mode === 'provider' || state.recovery_pending)
  const adapters = state?.adapters ?? []
  const providers = providerOptions(state?.providers, state?.provider, state?.provider_title)
  const providerName = state?.provider_title || state?.provider || ''
  const status = !state ? tr('bridgeLoading')
    : state.mode === 'bridge'
      ? state.ready ? tr('bridgeReady') : tr('bridgeNeedsRepair')
      : state.mode === 'provider'
        ? tr(state.ready ? 'providerReady' : 'providerNeedsRepair', { provider: providerName })
        : state.mode === 'nat' ? tr('networkNAT') : state.mode === 'off' ? tr('off') : tr('bridgeCustom')
  const modeOptions: { value: Mode; label: string }[] = [
    { value: 'off', label: tr('off') },
    { value: 'nat', label: tr('networkNAT') },
    { value: 'bridge', label: tr('networkBridge') },
  ]
  if (offersProviderMode(state)) modeOptions.push({ value: 'provider', label: tr('networkProvider') })

  return (
    <SetGroup title={tr('catNetwork')} note={tr('bridgeApplyHint')}>
      <SetValue title={tr('bridgeCurrent')} value={status} />
      <SetRow
        title={tr('networkTitle')}
        desc={tr('bridgeModeDesc')}
        disabled={locked || active || stagedDirty || state?.mode === 'custom'}
        reason={running || state?.running ? tr('bridgeStopFirst') : stagedDirty ? tr('bridgeSaveOther') : undefined}
        block={
          <Segmented label={tr('networkTitle')} value={mode} wide onChange={setMode} options={modeOptions} />
        }
      />
      {mode === 'bridge' && (
        <SetRow
          title={tr('bridgeUplink')}
          desc={tr(active ? 'bridgeLiveSwitchHint' : 'bridgeUplinkHint')}
          disabled={locked || stagedDirty || (active && !canSwitchRunning) || state?.mode === 'custom'}
          block={
            <div className="bridge-adapters" role="radiogroup" aria-label={tr('bridgeUplink')}>
              {adapters.map((adapter) => (
                <label key={adapter.guid} className="bridge-adapter">
                  <input type="radio" name={`bridge-uplink-${name}`} value={adapter.guid} checked={adapter.guid === uplink} disabled={adapter.status !== 'Up'} onChange={() => setUplink(adapter.guid)} />
                  <span>
                    <strong>{adapter.name}</strong>
                    <span className="srow-desc">{adapter.description}</span>
                    <span className="srow-desc">{adapter.status === 'Up' ? tr('bridgeConnected') : tr('bridgeDisconnected')} · {adapter.speed}</span>
                  </span>
                </label>
              ))}
              {adapters.length === 0 && <span className="muted">{tr('bridgeNoAdapters')}</span>}
            </div>
          }
        />
      )}
      {mode === 'provider' && (
        <SetRow
          title={tr('providerTitle')}
          desc={tr(active ? 'providerLiveSwitchHint' : 'providerHint')}
          disabled={locked || stagedDirty || (active && !canSwitchRunning) || state?.mode === 'custom'}
          block={
            <div className="bridge-adapters" role="radiogroup" aria-label={tr('providerTitle')}>
              {providers.map((option) => (
                <label key={option.value} className="bridge-adapter">
                  <input type="radio" name={`network-provider-${name}`} value={option.value} checked={option.value === provider} disabled={option.disabled} onChange={() => setProvider(option.value)} />
                  <span>
                    <strong>{option.label}</strong>
                    {option.detail && <span className="srow-desc">{option.detail}</span>}
                    <span className="srow-desc mono">{option.value}</span>
                  </span>
                </label>
              ))}
              {providers.length === 0 && <span className="muted">{tr('providerNone')}</span>}
            </div>
          }
        />
      )}
      {state?.mode === 'bridge' && state.uplink_name && (
        <SetValue title={tr('bridgeUplink')} value={state.uplink_name} />
      )}
      {mode === 'bridge' && <NpcapDependency plan={plan} locale={locale} disabled={locked || stagedDirty} onBusy={(value) => { setBusy(value); onBusy(value) }} onInstalled={() => setDependencyRefresh((value) => value + 1)} />}
      {state?.recovery_pending && <div className="notice notice-warn" role="status">{tr('bridgeRecoveryPending')}</div>}
      {planning && <div className="srow-desc" role="status">{tr('bridgePlanPending')}</div>}
      <NetworkErrorNotice error={planError} locale={locale} />
      {state?.notes?.map((note) => <div key={note} className="srow-desc">{note}</div>)}
      <NetworkErrorNotice error={error} locale={locale} />
      <SetRow
        title={tr('bridgeApplyTitle')}
        desc={tr('bridgeIndependentHint')}
        control={
          <Button busy={busy} disabled={locked || stagedDirty || planning || !!planError || (active && !canSwitchRunning) || (!changed && !canRepair) || (mode === 'bridge' && !uplink) || (mode === 'provider' && !provider) || state?.mode === 'custom'} onClick={apply}>
            {changed ? tr('bridgeApply') : tr('bridgeRepair')}
          </Button>
        }
      />
    </SetGroup>
  )
}
