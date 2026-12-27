import '../i18n/domains/settings.gen'
import { t } from '../i18n'
import type { I18nKey } from '../i18n'
import type { Locale } from '../types'
import { offersProviderMode, providerOptions } from '../lib/networkMode'
import { useVMNetworkConfig } from './vmSettings/useVMNetworkConfig'
import { NpcapDependency } from './NpcapDependency'
import { NetworkErrorNotice } from './NetworkErrorNotice'
import { Button } from '../ui/controls'
import { Segmented, SetGroup, SetRow, SetValue } from '../ui/settings'

export function VMNetworkSettings({ name, locale, running, disabled, stagedDirty, packetUplink, onBusy, onSaved }: {
  name: string
  locale: Locale
  running: boolean
  disabled: boolean
  stagedDirty: boolean
  packetUplink: boolean
  onBusy: (busy: boolean) => void
  onSaved: () => void
}) {
  const tr = (key: I18nKey, vars?: Record<string, string | number>) => t(locale, key, vars)
  const {
    state, mode, uplink, provider, busy, error, active, locked, changed, modeDisabled, uplinkDisabled,
    plan, planning, planError, canApply, apply, changeMode, changeUplink, changeProvider, changeBusy, refreshPlan,
  } = useVMNetworkConfig({ name, locale, running, disabled: disabled || stagedDirty, editor: 'advanced', onBusy, onSaved })
  const adapters = state?.adapters ?? []
  const status = !state ? tr('bridgeLoading')
    : state.mode === 'bridge'
      ? state.ready ? tr('bridgeReady') : tr('bridgeNeedsRepair')
      : state.mode === 'provider'
        ? tr(state.ready ? 'providerReady' : 'providerNeedsRepair', { provider: state.provider_title || state.provider })
        : state.mode === 'nat' ? tr('networkNAT') : state.mode === 'off' ? tr('off') : tr('bridgeCustom')

  const providers = providerOptions(state?.providers, state?.provider, state?.provider_title)

  return (
    <SetGroup title={tr('catNetwork')} note={tr('bridgeApplyHint')}>
      <SetValue title={tr('bridgeCurrent')} value={status} />
      <SetRow
        title={tr('networkTitle')}
        desc={tr('bridgeModeDesc')}
        disabled={modeDisabled}
        reason={running || state?.running ? tr('bridgeStopFirst') : stagedDirty ? tr('bridgeSaveOther') : undefined}
        block={
          <Segmented label={tr('networkTitle')} value={mode} wide onChange={changeMode} options={[
            { value: 'off', label: tr('off') },
            { value: 'nat', label: tr('networkNAT') },
            ...(packetUplink || mode === 'bridge' || state?.mode === 'bridge' ? [{ value: 'bridge' as const, label: tr('networkBridge') }] : []),
            ...(offersProviderMode(state) ? [{ value: 'provider' as const, label: tr('networkProvider') }] : []),
          ]} />
        }
      />
      {mode === 'bridge' && (
        <SetRow
          title={tr('bridgeUplink')}
          desc={tr(active ? 'bridgeLiveSwitchHint' : 'bridgeUplinkHint')}
          disabled={uplinkDisabled}
          block={
            <div className="bridge-adapters" role="radiogroup" aria-label={tr('bridgeUplink')}>
              {adapters.map((adapter) => (
                <label key={adapter.guid} className="bridge-adapter">
                  <input type="radio" name={`bridge-uplink-${name}`} value={adapter.guid} checked={adapter.guid === uplink} disabled={adapter.status !== 'Up'} onChange={() => changeUplink(adapter.guid)} />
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
          disabled={uplinkDisabled}
          block={
            <div className="bridge-adapters" role="radiogroup" aria-label={tr('providerTitle')}>
              {providers.map((option) => (
                <label key={option.value} className="bridge-adapter">
                  <input type="radio" name={`network-provider-${name}`} value={option.value} checked={option.value === provider} disabled={option.disabled} onChange={() => changeProvider(option.value)} />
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
      {mode === 'bridge' && <NpcapDependency plan={plan} locale={locale} disabled={locked} onBusy={changeBusy} onInstalled={refreshPlan} />}
      {state?.recovery_pending && <div className="notice notice-warn" role="status">{tr('bridgeRecoveryPending')}</div>}
      {planning && <div className="srow-desc" role="status">{tr('bridgePlanPending')}</div>}
      <NetworkErrorNotice error={planError} locale={locale} />
      {state?.notes?.map((note) => <div key={note} className="srow-desc">{note}</div>)}
      <NetworkErrorNotice error={error} locale={locale} />
      <SetRow
        title={tr('bridgeApplyTitle')}
        desc={tr('bridgeIndependentHint')}
        control={
          <Button busy={busy} disabled={!canApply} onClick={apply}>
            {changed ? tr('bridgeApply') : tr('bridgeRepair')}
          </Button>
        }
      />
    </SetGroup>
  )
}
