import { Camera, RefreshCw } from 'lucide-react'
import React, { useEffect, useMemo, useRef, useState } from 'react'
import { I18nKey, t } from '../../i18n'
import { isMacOSDriver } from '../../lib/endpoints'
import { hostCapabilities } from '../../lib/hostCapabilities'
import type { HostReport, Locale, VMWebcamSettings } from '../../types'
import { IconButton } from '../../ui/controls'
import { PopupSelect, SetGroup, SetRow, Switch } from '../../ui/settings'
import { errorToast, type ToastInput } from '../../ui/toast'
import { api } from '../../wails'

const AUTO_CAMERA_OPT = '__auto'

type WebcamListener = (next: VMWebcamSettings) => void
const webcamListeners = new Map<string, Set<WebcamListener>>()

function webcamVMKey(driverID: string, vm: string): string {
  return `${driverID || 'builtin.driver.reims-macos'}:${vm}`
}

function subscribeVMWebcamSettings(driverID: string, vm: string, listener: WebcamListener): () => void {
  const key = webcamVMKey(driverID, vm)
  let set = webcamListeners.get(key)
  if (!set) {
    set = new Set()
    webcamListeners.set(key, set)
  }
  set.add(listener)
  return () => {
    set?.delete(listener)
    if (set && set.size === 0) webcamListeners.delete(key)
  }
}

function publishVMWebcamSettings(driverID: string, vm: string, next: VMWebcamSettings): void {
  const set = webcamListeners.get(webcamVMKey(driverID, vm))
  if (!set) return
  for (const listener of set) {
    listener(next)
  }
}

interface Options {
  locale: Locale
  driverID: string
  vm: string
  running: boolean
  host: HostReport
  shown: boolean
  onToast: (toast: ToastInput) => void
}

export function useVMWebcam({ locale, driverID, vm, running, host, shown, onToast }: Options) {
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  const visible = shown && hostCapabilities(host).webcam && isMacOSDriver(driverID)
  const [settings, setSettings] = useState<VMWebcamSettings | null>(null)
  const [busy, setBusy] = useState(false)
  const [refreshing, setRefreshing] = useState(false)
  const busyRef = useRef(false)
  const reqSeqRef = useRef(0)

  const load = (isRefresh: boolean) => {
    if (!visible || !vm) return
    const reqSeq = ++reqSeqRef.current
    if (isRefresh) setRefreshing(true)
    api.GetVMWebcamSettings(driverID, vm)
      .then((res) => {
        if (reqSeqRef.current !== reqSeq) return
        if (isRefresh) {
          publishVMWebcamSettings(driverID, vm, res)
        } else {
          setSettings(res)
        }
      })
      .catch((e) => {
        if (isRefresh && reqSeqRef.current === reqSeq) {
          onToast(errorToast(locale, tr('webcamSaveFailed'), e))
        }
      })
      .finally(() => {
        if (isRefresh && reqSeqRef.current === reqSeq) setRefreshing(false)
      })
  }

  useEffect(() => {
    reqSeqRef.current += 1
    busyRef.current = false
    setSettings(null)
    setBusy(false)
    setRefreshing(false)
  }, [driverID, vm])

  useEffect(() => {
    if (!visible || !vm) return
    return subscribeVMWebcamSettings(driverID, vm, (next) => {
      reqSeqRef.current += 1
      setSettings(next)
    })
  }, [visible, driverID, vm])

  useEffect(() => {
    if (!visible || !vm || busyRef.current) return
    load(false)
  }, [visible, driverID, vm, running])

  const cameras = settings?.cameras ?? []
  const cameraOptions = useMemo(() => {
    const opts: Array<{ value: string; label: string; detail?: string }> = [
      { value: AUTO_CAMERA_OPT, label: tr('webcamAutoDefault') },
      ...cameras.map((c) => ({
        value: c.id,
        label: c.name || c.id,
        detail: c.is_ir ? tr('webcamIRTag') : undefined,
      })),
    ]
    const savedID = settings?.device_id?.trim()
    if (savedID && !opts.some((o) => o.value.toLowerCase() === savedID.toLowerCase())) {
      opts.push({
        value: savedID,
        label: savedID,
        detail: tr('webcamDisconnectedOption'),
      })
    }
    return opts
  }, [cameras, settings?.device_id, locale])

  const selectedCameraValue = useMemo(() => {
    const saved = settings?.device_id?.trim()
    if (!saved) return AUTO_CAMERA_OPT
    return cameraOptions.find((o) => o.value.toLowerCase() === saved.toLowerCase())?.value ?? saved
  }, [cameraOptions, settings?.device_id])

  const update = async (nextEnabled: boolean, nextOptValue: string, kind: 'toggle' | 'camera') => {
    if (!visible || !vm || busyRef.current) return
    busyRef.current = true
    setBusy(true)
    const reqSeq = ++reqSeqRef.current
    const deviceID = nextOptValue === AUTO_CAMERA_OPT ? '' : nextOptValue
    try {
      const updated = await api.SetVMWebcamSettings(driverID, vm, nextEnabled, deviceID)
      if (reqSeqRef.current === reqSeq) {
        publishVMWebcamSettings(driverID, vm, updated)
      }
      if (kind === 'toggle') {
        onToast({ kind: 'ok', title: tr(nextEnabled ? 'webcamToastEnabled' : 'webcamToastDisabled') })
      } else {
        const label = cameraOptions.find((o) => o.value === nextOptValue)?.label || tr('webcamAutoDefault')
        onToast({ kind: 'ok', title: tr('webcamToastCameraChanged', { camera: label }) })
      }
    } catch (e) {
      onToast(errorToast(locale, tr('webcamSaveFailed'), e))
    } finally {
      busyRef.current = false
      setBusy(false)
    }
  }

  return {
    visible,
    settings,
    busy,
    refreshing,
    runtimeSupported: settings ? settings.runtime_supported : true,
    cameraOptions,
    selectedCameraValue,
    hasCameras: cameras.length > 0,
    toggle: (enabled: boolean) => void update(enabled, selectedCameraValue, 'toggle'),
    selectCamera: (value: string) => void update(true, value, 'camera'),
    refresh: () => load(true),
  }
}

export const InspectorWebcamRows: React.FC<{
  locale: Locale
  state: ReturnType<typeof useVMWebcam>
  disabled: boolean
}> = ({ locale, state, disabled }) => {
  if (!state.visible || !state.settings?.supported) return null
  const tr = (k: I18nKey) => t(locale, k)
  const locked = disabled || state.busy || !state.runtimeSupported
  return (
    <>
      <div className="insp-row has-sep">
        <div className="insp-dns-head">
          <span className="insp-field-label">{tr('webcamTitle')}</span>
          {state.settings.streaming && (
            <span className="conn-meta ok-text"><Camera size={12} aria-hidden="true" /> {tr('webcamStreamingBadge')}</span>
          )}
        </div>
        <Switch
          label={tr('webcamTitle')}
          checked={!!state.settings.enabled}
          disabled={locked}
          onChange={state.toggle}
        />
      </div>
      {!state.runtimeSupported ? (
        <div className="insp-field-block">
          <div className="insp-field-hint">{tr('webcamRuntimeUnsupported')}</div>
        </div>
      ) : state.settings.enabled ? (
        <div className="insp-field-block has-sep">
          <div className="insp-field-top">
            <span className="insp-field-label">{tr('webcamCamera')}</span>
            <PopupSelect
              label={tr('webcamCamera')}
              value={state.selectedCameraValue}
              options={state.cameraOptions}
              disabled={disabled || state.busy}
              onChange={state.selectCamera}
            />
          </div>
          {!state.hasCameras && (
            <div className="insp-field-hint">{tr('webcamNoCameras')}</div>
          )}
        </div>
      ) : null}
    </>
  )
}

export const WebcamSettingsSection: React.FC<{
  locale: Locale
  running: boolean
  state: ReturnType<typeof useVMWebcam>
}> = ({ locale, running, state }) => {
  if (!state.visible || !state.settings?.supported) return null
  const tr = (k: I18nKey) => t(locale, k)
  const desc = !state.runtimeSupported
    ? tr('webcamRuntimeUnsupported')
    : !state.hasCameras
      ? tr('webcamNoCameras')
      : tr(running ? 'webcamRunningHint' : 'webcamStoppedHint')

  return (
    <SetGroup title={tr('webcamTitle')} note={state.settings.streaming ? tr('webcamStreamingBadge') : undefined}>
      <SetRow
        title={tr('webcamTitle')}
        desc={tr('webcamDesc')}
        disabled={!state.runtimeSupported}
        reason={tr('webcamRuntimeUnsupported')}
        control={
          <Switch
            label={tr('webcamTitle')}
            checked={!!state.settings.enabled}
            disabled={state.busy || !state.runtimeSupported}
            onChange={state.toggle}
          />
        }
      />
      <SetRow
        title={tr('webcamCamera')}
        desc={desc}
        disabled={!state.runtimeSupported || !state.settings.enabled}
        control={
          <div className="hstack">
            <PopupSelect
              label={tr('webcamCamera')}
              value={state.selectedCameraValue}
              options={state.cameraOptions}
              disabled={state.busy || !state.runtimeSupported || !state.settings.enabled}
              onChange={state.selectCamera}
            />
            <IconButton
              small
              label={tr('webcamRefresh')}
              icon={<RefreshCw size={14} aria-hidden="true" />}
              busy={state.refreshing}
              disabled={state.busy || !state.runtimeSupported}
              onClick={state.refresh}
            />
          </div>
        }
      />
    </SetGroup>
  )
}
