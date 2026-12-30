import { Activity, ChevronRight, SlidersHorizontal, Wifi } from 'lucide-react'
import React, { useEffect, useMemo, useRef } from 'react'
import '../../i18n/domains/settings.gen'
import { I18nKey, t } from '../../i18n'
import { deriveSettingsResolutionState, normalizeResolution } from '../../lib/displayResolution'
import { memorySafeLimitGB, parseMemoryGB } from '../../lib/format'
import type { HostReport, Locale, PendingChange, VMBusyAction, VMDetail, VMStats } from '../../types'
import { Button } from '../../ui/controls'
import { PopupSelect, Segmented, Switch } from '../../ui/settings'
import type { ToastInput } from '../../ui/toast'
import { NetworkErrorNotice } from '../NetworkErrorNotice'
import { NpcapDependency } from '../NpcapDependency'
import { useTargetDisplay } from '../vmSettings/targetDisplay'
import { DISPLAY_COUNTS, useVMHardwareForm } from '../vmSettings/useVMHardwareForm'
import { useVMNetworkConfig } from '../vmSettings/useVMNetworkConfig'
import { HostDNSRows, type useHostDNS } from './hostDNS'

interface Props {
  children: (config: React.ReactNode) => React.ReactNode
  locale: Locale
  driverID: string
  vmName: string
  detail: VMDetail | null
  detailStale?: boolean
  stats: VMStats | null
  host: HostReport
  running: boolean
  suspended: boolean
  installing: boolean
  pending: PendingChange[]
  fixedModeSupported: boolean
  hostDNS: ReturnType<typeof useHostDNS>
  canUseHostDNS: boolean
  busyAction?: VMBusyAction
  preventSleepBusy?: boolean
  focusRequest?: { field: 'cpu' | 'mem' | 'gfx'; seq: number } | null
  onCopy: (text: string) => void
  onTypeText: (text: string) => void
  onTogglePreventSleep: (enabled: boolean) => Promise<void> | void
  onOpenAdvancedSettings: () => void
  onSaved: () => void
  onRestart: () => void
  onToast: (toast: ToastInput) => void
  onError: (title: string, e: unknown) => void
}

export const VMInspectorConfig: React.FC<Props> = ({
  children,
  locale,
  driverID,
  vmName,
  detail,
  detailStale = false,
  stats,
  host,
  running,
  suspended,
  installing,
  pending,
  fixedModeSupported,
  hostDNS,
  canUseHostDNS,
  busyAction,
  preventSleepBusy = false,
  focusRequest,
  onCopy,
  onTypeText,
  onTogglePreventSleep,
  onOpenAdvancedSettings,
  onSaved,
  onRestart,
  onToast,
  onError,
}) => {
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  const detailMatches = !!detail && detail.name === vmName
  const rootRef = useRef<HTMLDivElement>(null)
  const gtSleepActive = stats?.guest_tools_sleep_guard ?? detail?.guest_tools_sleep_active ?? false

  useEffect(() => {
    if (!focusRequest) return
    const target = rootRef.current?.querySelector<HTMLElement>(`[data-insp-field="${focusRequest.field}"]`)
    if (!target) return
    target.scrollIntoView({ block: 'nearest', behavior: 'smooth' })
    const focusable = target.matches('input, button, select') ? target : target.querySelector<HTMLElement>('input, button, select')
    focusable?.focus({ preventScroll: true })
  }, [focusRequest])
  const matchedDetail = detailMatches ? detail : null
  const maxCPUs = Math.max(matchedDetail?.cpus || 4, Math.min(32, host.logical_cpus || 16))
  const baseMemGB = Math.max(4, Math.round(parseMemoryGB(matchedDetail?.memory) ?? 8))
  const maxMemGB = Math.max(baseMemGB, Math.min(128, Math.max(16, memorySafeLimitGB(host) || 32)))
  const baseDisplays = Math.min(4, Math.max(1, matchedDetail?.displays || 1))
  const baseRes = normalizeResolution(matchedDetail?.resolution) || '2560x1600'

  const base = useMemo(() => ({
    name: matchedDetail?.name ?? '', cpus: matchedDetail?.cpus || 4, memory: `${baseMemGB}G`,
    resolution: baseRes, displays: baseDisplays,
  }), [matchedDetail?.name, matchedDetail?.cpus, baseMemGB, baseRes, baseDisplays])
  const {
    form, set, dirty, changedCount, resetForm, busy: saving, submit,
  } = useVMHardwareForm(`${driverID}:${vmName}`, base, 'inspector')
  const cpus = form.cpus ?? base.cpus
  const memGB = parseMemoryGB(form.memory) ?? baseMemGB
  const resolution = form.resolution ?? baseRes
  const displays = form.displays ?? baseDisplays

  const display = useTargetDisplay({
    locale,
    driverID,
    vm: vmName,
    running,
    host,
    shown: detailMatches,
    onToast,
    isBlocked: () => !detailMatches || detailStale || saving || suspended,
  })

  const {
    state: netInfo, mode: netMode, uplink: netUplink, error: netError, busy: netApplying,
    active: netActive, custom: netIsCustom, changed: netDirty, canSwitchUplink, canRepair: canRepairNet,
    modeDisabled: netModeDisabled, uplinkDisabled: netUplinkDisabled, canApply: canApplyNet,
    plan, planning, planError, apply: applyNetwork, cancel: cancelNetwork,
    changeMode, changeUplink, changeBusy, refreshPlan, setWiFi, setBluetooth, wifiLocked, bluetoothLocked, bluetoothHint,
  } = useVMNetworkConfig({
    name: vmName, locale, running, detail: matchedDetail, editor: 'inspector',
    disabled: !matchedDetail || detailStale || suspended, onSaved,
  })

  const resState = useMemo(() => deriveSettingsResolutionState({
    form: {
      graphics: matchedDetail?.graphics ?? 'reims-vgpu',
      resolution,
      auto_resolution: false,
      borderless: !!matchedDetail?.borderless,
    },
    displayProfile: display.displayProfile,
    fixedModeSupported,
    forceCustomRes: false,
  }), [matchedDetail?.graphics, matchedDetail?.borderless, resolution, display.displayProfile, fixedModeSupported])

  const resOptions = useMemo(() => {
    const seen = new Set<string>()
    const list: { value: string; label: string }[] = []
    for (const p of resState.activePresets) {
      const val = normalizeResolution(p.resolution)
      if (!val || seen.has(val)) continue
      seen.add(val)
      list.push({ value: val, label: val.replace('x', '×') })
    }
    if (!seen.has(resolution)) {
      list.unshift({ value: resolution, label: resolution.replace('x', '×') })
    }
    return list
  }, [resState.activePresets, resolution])

  const cpuDirty = !!matchedDetail && dirty('cpus')
  const memDirty = !!matchedDetail && dirty('memory')
  const dirtyCount = matchedDetail ? changedCount : 0

  const pendingCPU = pending.find((p) => p.field === 'cpus')
  const pCores = host.p_core_count > 0 ? host.p_core_count : 0
  const exceedsPCores = pCores > 0 && cpus > pCores
  const formDisabled = !matchedDetail || detailStale || suspended || saving

  const commitStaged = async (andRestart: boolean) => {
    if (formDisabled || !dirtyCount) return
    const result = await submit()
    if (!result) return
    if (result.kind !== 'saved') {
      onError(tr('failGeneric'), result.kind === 'invalid' ? result.issues[0].message : result.error)
    } else if (!result.stale) {
      onSaved()
      if (andRestart && running) onRestart()
    }
  }

  const cpuPct = maxCPUs > 1 ? ((cpus - 1) / (maxCPUs - 1)) * 100 : 100
  const memPct = maxMemGB > 4 ? ((memGB - 4) / (maxMemGB - 4)) * 100 : 100

  const nicOptions = (netInfo?.adapters ?? []).map((a) => ({
    value: a.guid,
    label: a.name || a.description || a.guid,
    detail: a.status === 'Up' ? (a.speed || tr('bridgeConnected')) : tr('bridgeDisconnected'),
    disabled: a.status !== 'Up',
  }))

  return children(
    <div ref={rootRef} className="insp-config-stack">
      <section className="insp-group">
        <div className="insp-group-title">{tr('inspectorGroupComputeDisplay')}</div>
        <div className="insp-card">
          <div className="insp-field-block" data-insp-field="cpu">
            <div className="insp-field-top">
              <span className="insp-field-label">
                {tr('inspectorFieldCPU')}
                {pendingCPU && !cpuDirty && <span className="insp-pending-dot" aria-hidden="true" />}
              </span>
              {cpuDirty ? (
                <span className="insp-field-diff">
                  <span className="muted">{matchedDetail?.cpus} →</span>{' '}
                  <span className="accent-val">{tr('cores', { n: cpus })}</span>
                </span>
              ) : pendingCPU ? (
                <span className="insp-field-pending">{tr('inspectorPendingVal', { val: pendingCPU.to })}</span>
              ) : (
                <span className="insp-field-val">{tr('cores', { n: cpus })}</span>
              )}
            </div>
            <div className="insp-slider-wrap">
              <input
                type="range"
                className="insp-slider"
                min={1}
                max={maxCPUs}
                step={1}
                value={cpus}
                disabled={formDisabled}
                aria-label={tr('inspectorFieldCPU')}
                style={{ '--slider-pct': `${cpuPct}%` } as React.CSSProperties}
                onChange={(e) => set({ cpus: Number(e.target.value) })}
              />
            </div>
            {exceedsPCores && (
              <div className="insp-field-hint">{tr('inspectorExceedsPCores', { n: pCores })}</div>
            )}
          </div>

          <div className="insp-field-block has-sep" data-insp-field="mem">
            <div className="insp-field-top">
              <span className="insp-field-label">{tr('inspectorFieldMemory')}</span>
              {memDirty ? (
                <span className="insp-field-diff">
                  <span className="muted">{baseMemGB} GB →</span>{' '}
                  <span className="accent-val">{memGB} GB</span>
                </span>
              ) : (
                <span className="insp-field-val">{memGB} GB</span>
              )}
            </div>
            <div className="insp-slider-wrap">
              <input
                type="range"
                className="insp-slider"
                min={4}
                max={maxMemGB}
                step={2}
                value={memGB}
                disabled={formDisabled}
                aria-label={tr('inspectorFieldMemory')}
                style={{ '--slider-pct': `${memPct}%` } as React.CSSProperties}
                onChange={(e) => set({ memory: `${e.target.value}G` })}
              />
            </div>
          </div>

          <div className="insp-row has-sep" data-insp-field="gfx">
            <span className="insp-field-label">{tr('inspectorFieldResolution')}</span>
            <PopupSelect
              label={tr('inspectorFieldResolution')}
              value={resolution}
              options={resOptions}
              disabled={formDisabled}
              onChange={(resolution) => set({ resolution })}
            />
          </div>

          <div className="insp-row has-sep">
            <span className="insp-field-label">{tr('inspectorFieldDisplays')}</span>
            <Segmented
              label={tr('inspectorFieldDisplays')}
              value={displays}
              options={DISPLAY_COUNTS.map((o) => ({ ...o, disabled: formDisabled }))}
              onChange={(displays) => set({ displays })}
            />
          </div>

          {dirtyCount > 0 && (
            <div className="insp-commit-bar" role="status">
              <span className="insp-commit-summary">{tr('inspectorUnsavedCount', { n: dirtyCount })}</span>
              <div className="insp-commit-actions">
                <Button variant="ghost" disabled={formDisabled} onClick={resetForm}>{tr('inspectorUndo')}</Button>
                <Button variant="secondary" busy={saving} disabled={formDisabled} onClick={() => void commitStaged(false)}>{tr('inspectorSave')}</Button>
                {running && (
                  <Button variant="primary" busy={saving} disabled={formDisabled} onClick={() => void commitStaged(true)}>
                    {tr('inspectorSaveRestart')}
                  </Button>
                )}
              </div>
            </div>
          )}
        </div>
      </section>

      <section className="insp-group">
        <div className="insp-group-title">{tr('inspectorGroupLiveSession')}</div>
        <div className="insp-card">
          <div className="insp-row">
            <span className="insp-field-label">{tr('inspectorTargetDisplay')}</span>
            <PopupSelect
              label={tr('inspectorTargetDisplay')}
              value={display.selectedDisplayValue}
              options={display.displayOptions}
              disabled={!matchedDetail || detailStale || suspended || display.displayBusy || display.displayStatus === null}
              onChange={(v) => void display.handleTargetDisplayChange(v)}
            />
          </div>
          {!installing && matchedDetail && !matchedDetail.guest_tools_disabled && (
            <div className="insp-row has-sep">
              <div className="insp-dns-head">
                <span className="insp-field-label">{tr('inspectorPreventSleep')}</span>
                {gtSleepActive && (
                  <span className="conn-meta ok-text"><Activity size={12} aria-hidden="true" /> {tr('guestToolsSleepActive')}</span>
                )}
              </div>
              <Switch
                label={tr('inspectorPreventSleep')}
                checked={!!matchedDetail.guest_tools_prevent_sleep}
                disabled={detailStale || suspended || preventSleepBusy || busyAction !== undefined}
                onChange={(enabled) => {
                  void onTogglePreventSleep(enabled)
                }}
              />
            </div>
          )}
        </div>
      </section>

      <section className="insp-group">
        <div className="insp-group-title">{tr('inspectorGroupNetwork')}</div>
        <div className="insp-card">
          <div className="insp-field-block">
            <div className="insp-field-top">
              <span className="insp-field-label">{tr('inspectorFieldNetMode')}</span>
              <Segmented
                label={tr('inspectorFieldNetMode')}
                value={netMode}
                options={[
                  { value: 'off', label: tr('netOff'), disabled: netModeDisabled },
                  { value: 'nat', label: 'NAT', disabled: netModeDisabled },
                  { value: 'bridge', label: tr('netBridge'), disabled: netModeDisabled },
                ]}
                onChange={changeMode}
              />
            </div>
            {netIsCustom && <div className="insp-field-hint">{tr('bridgeCustom')}</div>}
            {!netIsCustom && netActive && <div className="insp-field-hint">{tr('bridgeStopFirst')}</div>}
          </div>

          {netMode === 'bridge' && !netIsCustom && (
            <div className="insp-field-block has-sep">
              <div className="insp-field-top">
                <span className="insp-field-label">{tr('inspectorFieldHostNIC')}</span>
                {nicOptions.length > 0 ? (
                  <PopupSelect
                    label={tr('inspectorFieldHostNIC')}
                    value={netUplink}
                    options={nicOptions}
                    disabled={netUplinkDisabled || netInfo?.wifi_enabled}
                    onChange={changeUplink}
                  />
                ) : (
                  <span className="insp-field-hint">{tr(netInfo ? 'bridgeNoAdapters' : 'bridgeLoading')}</span>
                )}
              </div>
              {netActive && canSwitchUplink && <div className="insp-field-hint">{tr('bridgeLiveSwitchHint')}</div>}
            </div>
          )}

          {host.os === 'windows' && netInfo && ((!netIsCustom && netMode !== 'off') || netInfo.wifi_enabled) && (
            <div className="insp-field-block has-sep">
              <div className="insp-field-top">
                <span className="insp-field-label">{tr('wifiTitle')}</span>
                <Switch
                  label={tr('wifiTitle')}
                  checked={netInfo.wifi_enabled}
                  disabled={formDisabled || wifiLocked}
                  onChange={(enabled) => { void setWiFi(enabled) }}
                />
              </div>
              <div className="insp-field-hint">{tr(netMode === 'bridge' ? (netInfo.wifi_available ? 'wifiBridgeHint' : 'wifiBridgeRuntimeHint') : (netInfo.wifi_available ? 'wifiScanHint' : 'wifiRuntimeHint'))}</div>
              {netActive && <div className="insp-field-hint">{tr('wifiStopHint')}</div>}
              {!netActive && netInfo.bluetooth_enabled && <div className="insp-field-hint">{tr('bluetoothDisableFirst')}</div>}
            </div>
          )}

          {host.os === 'windows' && netInfo && ((!netIsCustom && netMode !== 'off') || netInfo.bluetooth_enabled) && (
            <div className="insp-field-block has-sep">
              <div className="insp-field-top">
                <span className="insp-field-label">{tr('bluetoothTitle')}</span>
                <Switch
                  label={tr('bluetoothTitle')}
                  checked={!!netInfo.bluetooth_enabled}
                  disabled={formDisabled || bluetoothLocked}
                  onChange={(enabled) => { void setBluetooth(enabled) }}
                />
              </div>
              <div className="insp-field-hint">{tr(bluetoothHint)}</div>
            </div>
          )}

          {netMode === 'bridge' && !netIsCustom && plan && (
            <div className="insp-net-extra has-sep">
              <NpcapDependency
                plan={plan}
                locale={locale}
                disabled={netUplinkDisabled}
                onBusy={changeBusy}
                onInstalled={refreshPlan}
              />
            </div>
          )}

          {(netInfo?.recovery_pending || planning || planError || netError || (netInfo?.notes && netInfo.notes.length > 0)) && (
            <div className="insp-field-block has-sep">
              {netInfo?.recovery_pending && <div className="notice notice-warn" role="status">{tr('bridgeRecoveryPending')}</div>}
              {planning && <div className="insp-field-hint" role="status">{tr('bridgePlanPending')}</div>}
              <NetworkErrorNotice error={planError} locale={locale} />
              {netInfo?.notes?.map((note) => <div key={note} className="insp-field-hint">{note}</div>)}
              <NetworkErrorNotice error={netError} locale={locale} />
            </div>
          )}

          {canUseHostDNS && matchedDetail && (
            <HostDNSRows
              locale={locale}
              detail={matchedDetail}
              running={running}
              busyAction={busyAction}
              state={hostDNS}
              onCopy={onCopy}
              onTypeText={onTypeText}
            />
          )}

          {(netDirty || canRepairNet) && (
            <div className="insp-net-bar" role="status">
              <span className="insp-net-warn">
                <Wifi size={13} aria-hidden="true" />
                <span>{tr(netDirty ? 'inspectorNetworkDisconnectWarn' : 'bridgeRecoveryPending')}</span>
              </span>
              <div className="insp-commit-actions">
                {netDirty && <Button variant="ghost" disabled={netApplying} onClick={cancelNetwork}>{tr('cancel')}</Button>}
                <Button variant="primary" busy={netApplying} disabled={!canApplyNet} onClick={() => void applyNetwork()}>
                  {tr(netDirty ? 'inspectorApply' : 'bridgeRepair')}
                </Button>
              </div>
            </div>
          )}
        </div>
      </section>

      <button type="button" className="insp-advanced-entry" disabled={!matchedDetail || detailStale || suspended} onClick={onOpenAdvancedSettings}>
        <span className="insp-advanced-left">
          <SlidersHorizontal size={14} aria-hidden="true" />
          <span>{tr('inspectorAdvancedEntry')}</span>
        </span>
        <ChevronRight size={14} aria-hidden="true" />
      </button>
    </div>
  )
}
