import { RefreshCw, Usb } from 'lucide-react'
import React, { useCallback, useEffect, useState } from 'react'
import type { usb } from '../../../wailsjs/go/models'
import { I18nKey, t } from '../../i18n'
import { Locale } from '../../types'
import { Button, Tip } from '../../ui/controls'
import { api } from '../../wails'

interface Props {
  locale: Locale
  driverID: string
  name: string
  /** A device is given to a running VM only. */
  state: string
  onError: (title: string, e: unknown) => void
  onToast: (title: string) => void
}

/** Why a device is not offered, in the person's language. */
const refusalKeys: Record<string, I18nKey> = {
  hub: 'usbRefuseHub',
  keyboard_mouse: 'usbRefuseKeyboardMouse',
  bluetooth: 'usbRefuseBluetooth',
  uas: 'usbRefuseUas',
  not_storage: 'usbRefuseNotStorage',
}

/**
 * The VM's USB page: this computer's iPhone, iPad, stick or drive given to the
 * running VM, as itself (Finder, Xcode) or as a disk (usb_flow.go, internal/usb).
 */
export const USBSection: React.FC<Props> = ({ locale, driverID, name, state, onError, onToast }) => {
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  const [view, setView] = useState<usb.StateView | null>(null)
  const [busy, setBusy] = useState('')
  const [modes, setModes] = useState<Record<string, string>>({})
  const [readOnly, setReadOnly] = useState<Record<string, boolean>>({})
  const running = state === 'running'

  const load = useCallback(() => {
    api.ListUSBDevices(driverID, name)
      .then((next) => setView(next ?? null))
      .catch((e) => {
        console.warn('[usb] ListUSBDevices failed:', driverID, name, e)
        setView(null)
      })
  }, [driverID, name])

  useEffect(() => {
    setBusy('')
    setModes({})
    setReadOnly({})
    load()
  }, [load, state])

  const attach = async (device: usb.DeviceView, mode: string) => {
    const id = device.device.instance_id
    setBusy(id)
    try {
      await api.AttachUSBDevice(driverID, name, id, mode, !!readOnly[id])
      onToast(device.device.name)
    } catch (e) {
      onError(tr('usbFailAttach'), e)
    } finally {
      setBusy('')
      load()
    }
  }

  const detach = async (device: usb.DeviceView) => {
    setBusy(device.device.instance_id)
    try {
      await api.DetachUSBDevice(driverID, name, device.device.instance_id)
    } catch (e) {
      onError(tr('usbFailDetach'), e)
    } finally {
      setBusy('')
      load()
    }
  }

  const repair = async () => {
    setBusy('*')
    try {
      await api.RepairUSBDevices()
      onToast(tr('usbRepair'))
    } catch (e) {
      onError(tr('usbFailRepair'), e)
    } finally {
      setBusy('')
      load()
    }
  }

  const devices = view?.devices ?? []
  const note = (text: string) => (
    <div className="usb-row">
      <span className="usb-note">{text}</span>
    </div>
  )
  return (
    <section className="vm-stage-conn" aria-label={tr('usbTitle')}>
      <div className="conn-list">
        <div className="usb-head">
          <div className="usb-head-text">
            <span className="usb-title">
              <Usb size={14} aria-hidden="true" /> {tr('usbTitle')}
            </span>
            <span className="usb-hint">{tr('usbHint')}</span>
          </div>
          <Tip label={tr('usbRepairHint')}>
            <Button variant="ghost" icon={<RefreshCw size={14} />} busy={busy === '*'} onClick={repair}>
              {tr('usbRepair')}
            </Button>
          </Tip>
        </div>
        {!view
          ? null
          : !view.supported
            ? note(tr('usbUnsupported'))
            : !running
              ? note(tr('usbNotRunning'))
              : devices.length === 0
                ? note(tr('usbEmpty'))
                : devices.map((device) => {
                    const id = device.device.instance_id
                    const held = device.port >= 0
                    // A UAS disk is given only as a disk; anything else that may
                    // be a disk may be either, so the person picks.
                    const canUSB = !device.refusal
                    const canDisk = !device.disk_refusal
                    const mode = canDisk ? (modes[id] ?? device.default_mode) : 'usb'
                    const refusal = device.refusal ? refusalKeys[device.refusal] : undefined
                    return (
                      <div className="usb-row" key={id}>
                        <div className="usb-info">
                          <span className="usb-name" title={device.device.name}>
                            {device.device.name}
                          </span>
                          <span className="usb-id" title={id}>
                            {device.kind} · {id}
                          </span>
                        </div>
                        <div className="usb-actions">
                          {held ? (
                            <>
                              <span className="usb-note">
                                {device.session?.message || tr('usbHeld')}
                                {` · ${tr('usbPort', { port: device.port })}`}
                              </span>
                              <Button variant="secondary" busy={busy === id} onClick={() => detach(device)}>
                                {tr('usbDetach')}
                              </Button>
                            </>
                          ) : !device.offered ? (
                            <span className="usb-note">{refusal ? tr(refusal) : tr('usbNotOffered')}</span>
                          ) : (
                            <>
                              {canUSB && canDisk && (
                                <Button
                                  variant="ghost"
                                  onClick={() =>
                                    setModes((prev) => ({ ...prev, [id]: mode === 'disk' ? 'usb' : 'disk' }))
                                  }
                                >
                                  {mode === 'disk' ? tr('usbModeDisk') : tr('usbModeUsb')}
                                </Button>
                              )}
                              {mode === 'disk' && (
                                <label className="usb-readonly">
                                  <input
                                    type="checkbox"
                                    checked={!!readOnly[id]}
                                    onChange={(e) => setReadOnly((prev) => ({ ...prev, [id]: e.target.checked }))}
                                  />
                                  {tr('usbReadOnly')}
                                </label>
                              )}
                              <Button variant="primary" busy={busy === id} onClick={() => attach(device, mode)}>
                                {tr('usbAttach')}
                              </Button>
                            </>
                          )}
                        </div>
                      </div>
                    )
                  })}
      </div>
    </section>
  )
}
