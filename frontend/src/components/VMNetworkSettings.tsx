import React, { useEffect, useState } from 'react'
import '../i18n/domains/settings.gen'
import { parseAppError, t } from '../i18n'
import type { I18nKey, ParsedAppError } from '../i18n'
import type { Locale, VMNetworkSettings as NetworkState } from '../types'
import { useNetworkPlan } from '../lib/useNetworkPlan'
import { NetworkMigrationNotice } from './NetworkMigrationNotice'
import { NetworkBackendChoice } from './NetworkBackendChoice'
import { NpcapDependency } from './NpcapDependency'
import { NetworkErrorNotice } from './NetworkErrorNotice'
import { Button } from '../ui/controls'
import { Segmented, SetGroup, SetRow, SetValue } from '../ui/settings'
import { api } from '../wails'

type Mode = 'off' | 'nat' | 'bridge'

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
  const [backend, setBackend] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<ParsedAppError | null>(null)
  const [dependencyRefresh, setDependencyRefresh] = useState(0)
  const { plan, planning, planError, migrationBlocked } = useNetworkPlan(name, mode, uplink, !!state, `${dependencyRefresh}:${locale}`, backend)

  useEffect(() => {
    let active = true
    setState(null)
    setBackend('')
    setError(null)
    api.GetVMNetworkSettings(name).then((next) => {
      if (!active) return
      setState(next)
      setDependencyRefresh((value) => value + 1)
      if (next.mode !== 'custom') setMode(next.mode as Mode)
      setUplink(next.uplink_guid)
    }).catch((err) => { if (active) setError(parseAppError(err)) })
    return () => { active = false }
  }, [name, running, locale])


  const apply = async () => {
    if (!state || busy || running || disabled || stagedDirty || planning || planError || migrationBlocked) return
    setBusy(true)
    onBusy(true)
    setError(null)
    try {
      const next = await api.ApplyVMNetworkBackend(name, mode, uplink, mode === 'bridge' && plan?.native_available ? backend : '')
      setState(next)
      setBackend('')
      setDependencyRefresh((value) => value + 1)
      setUplink(next.uplink_guid)
      onSaved()
    } catch (err) {
      setError(parseAppError(err))
      // 失败后读取实际状态；回滚未完成时保留修复入口。
      try { setState(await api.GetVMNetworkSettings(name)) } catch { /* 保留首个错误 */ }
    } finally {
      setBusy(false)
      onBusy(false)
    }
  }

  const locked = disabled || busy || running || !!state?.running || !state
  const changed = state && (mode !== state.mode || (mode === 'bridge' && uplink !== state.uplink_guid))
  const canRepair = state && (state.mode === 'bridge' || state.recovery_pending)
  const adapters = (state?.adapters ?? []).filter((adapter) => adapter.physical)
  const selectedAdapter = adapters.find((adapter) => adapter.guid === uplink)
  const independentExit = mode === 'bridge' && (plan ? plan.backend === 'packet' : state?.backend === 'packet')
  const status = !state ? tr('bridgeLoading')
    : state.mode === 'bridge'
      ? state.ready ? tr('bridgeReady') : tr('bridgeNeedsRepair')
      : state.mode === 'nat' ? tr('networkNAT') : state.mode === 'off' ? tr('off') : tr('bridgeCustom')

  return (
    <SetGroup title={tr('catNetwork')} note={tr('bridgeApplyHint')}>
      <SetValue title={tr('bridgeCurrent')} value={status} />
      {state?.running && (
        <SetValue title={tr('bridgeLive')} value={state.live_backend === 'tap' || state.live_backend === 'stream' ? tr('networkBridge') : state.live_backend === 'user' ? tr('networkNAT') : tr('bridgeUnknown')} />
      )}
      <SetRow
        title={tr('networkTitle')}
        desc={tr('bridgeModeDesc')}
        disabled={locked || stagedDirty || state?.mode === 'custom'}
        reason={running || state?.running ? tr('bridgeStopFirst') : stagedDirty ? tr('bridgeSaveOther') : undefined}
        block={
          <Segmented label={tr('networkTitle')} value={mode} wide onChange={(value) => { setMode(value); setBackend('') }} options={[
            { value: 'off', label: tr('off') },
            { value: 'nat', label: tr('networkNAT') },
            { value: 'bridge', label: tr('networkBridge') },
          ]} />
        }
      />
      {mode === 'bridge' && (
        <SetRow
          title={tr('bridgeUplink')}
          desc={tr('bridgeUplinkHint')}
          disabled={locked || stagedDirty}
          block={
            <div className="bridge-adapters" role="radiogroup" aria-label={tr('bridgeUplink')}>
              {adapters.map((adapter) => (
                <label key={adapter.guid} className="bridge-adapter">
                  <input type="radio" name={`bridge-uplink-${name}`} value={adapter.guid} checked={adapter.guid === uplink} disabled={adapter.status !== 'Up'} onChange={() => { setUplink(adapter.guid); setBackend('') }} />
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
      {mode === 'bridge' && uplink && (
        <NetworkBackendChoice
          plan={plan}
          backend={backend}
          locale={locale}
          disabled={locked || stagedDirty || planning}
          onChange={setBackend}
          fallback={independentExit ? tr('bridgeIndependentExit') : selectedAdapter?.bridged ? tr('bridgeReuse') : tr('bridgeIndependent')}
        />
      )}
      {state?.mode === 'bridge' && (state.tap_name || state.bridge_name) && (
        <SetValue title={tr('bridgeConnection')} value={`${state.bridge_name || '—'}${state.tap_name ? ` · ${state.tap_name}` : ''}`} />
      )}
      {mode === 'bridge' && <NpcapDependency plan={plan} locale={locale} disabled={locked || stagedDirty} onBusy={(value) => { setBusy(value); onBusy(value) }} onInstalled={() => setDependencyRefresh((value) => value + 1)} />}
      {state?.recovery_pending && <div className="notice notice-warn" role="status">{tr('bridgeRecoveryPending')}</div>}
      <NetworkMigrationNotice plan={plan} locale={locale} />
      {planning && <div className="srow-desc" role="status">{tr('bridgePlanPending')}</div>}
      <NetworkErrorNotice error={planError} locale={locale} />
      {state?.notes?.map((note) => <div key={note} className="srow-desc">{note}</div>)}
      <NetworkErrorNotice error={error} locale={locale} />
      <SetRow
        title={tr('bridgeApplyTitle')}
        desc={independentExit ? tr('bridgeIndependentHint') : tr('bridgeHostChange')}
        control={
          <Button busy={busy} disabled={locked || stagedDirty || planning || !!planError || migrationBlocked || (!changed && !canRepair && !plan?.migration_required) || (mode === 'bridge' && !uplink) || state?.mode === 'custom'} onClick={apply}>
            {plan?.migration_required ? tr('bridgeMigrate') : changed ? tr('bridgeApply') : tr('bridgeRepair')}
          </Button>
        }
      />
    </SetGroup>
  )
}
