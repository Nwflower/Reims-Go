import '../i18n/domains/settings.gen'
import { t } from '../i18n'
import type { I18nKey } from '../i18n'
import type { Locale } from '../types'
import { useVMNetworkConfig } from './vmSettings/useVMNetworkConfig'
import { NpcapDependency } from './NpcapDependency'
import { NetworkErrorNotice } from './NetworkErrorNotice'
import { Button } from '../ui/controls'
import { Segmented, SetGroup, SetRow, SetValue, Switch } from '../ui/settings'

export function VMNetworkSettings({ name, locale, running, disabled, stagedDirty, packetUplink, windows, onBusy, onSaved }: {
  name: string
  locale: Locale
  running: boolean
  disabled: boolean
  stagedDirty: boolean
  packetUplink: boolean
  windows: boolean
  onBusy: (busy: boolean) => void
  onSaved: () => void
}) {
  const tr = (key: I18nKey, vars?: Record<string, string | number>) => t(locale, key, vars)
  const {
    state, mode, uplink, busy, error, active, locked, changed, modeDisabled, uplinkDisabled,
    plan, planning, planError, canApply, apply, changeMode, changeUplink, changeBusy, refreshPlan,
    custom, setWiFi, setBluetooth, wifiLocked, bluetoothLocked, bluetoothHint,
  } = useVMNetworkConfig({ name, locale, running, disabled: disabled || stagedDirty, editor: 'advanced', onBusy, onSaved })
  const adapters = state?.adapters ?? []
  const status = !state ? tr('bridgeLoading')
    : state.mode === 'bridge'
      ? state.ready ? tr('bridgeReady') : tr('bridgeNeedsRepair')
      : state.mode === 'nat' ? tr('networkNAT') : state.mode === 'off' ? tr('off') : tr('bridgeCustom')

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
      {state?.mode === 'bridge' && state.uplink_name && (
        <SetValue title={tr('bridgeUplink')} value={state.uplink_name} />
      )}
      {windows && state && ((!custom && mode !== 'off') || state.wifi_enabled || state.bluetooth_enabled) && (
        <>
          <SetRow title={tr('wifiTitle')} desc={tr(active ? 'wifiStopHint' : state.bluetooth_enabled ? 'bluetoothDisableFirst'
            : mode === 'bridge' ? state.wifi_available ? 'wifiBridgeHint' : 'wifiBridgeRuntimeHint'
              : state.wifi_available ? 'wifiScanHint' : 'wifiRuntimeHint')}
            control={<Switch label={tr('wifiTitle')} checked={state.wifi_enabled} disabled={wifiLocked} onChange={setWiFi} />} />
          <SetRow title={tr('bluetoothTitle')} desc={tr(bluetoothHint)}
            control={<Switch label={tr('bluetoothTitle')} checked={!!state.bluetooth_enabled} disabled={bluetoothLocked} onChange={setBluetooth} />} />
        </>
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
