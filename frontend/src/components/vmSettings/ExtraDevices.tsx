import { useEffect, useState } from 'react'
import { parseAppError, t, type I18nKey } from '../../i18n'
import { REPO_URL } from '../../lib/titleMenu'
import type { Locale } from '../../types'
import { Button } from '../../ui/controls'
import { NumberField, SetGroup, SetRow } from '../../ui/settings'
import { api } from '../../wails'

interface Props {
  name: string
  locale: Locale
  running: boolean
  windowsRuntime: boolean
  fyrunEngine?: boolean
  disabled: boolean
  stagedDirty: boolean
  onBusy: (busy: boolean) => void
  onSaved?: () => void
}

type Devices = Awaited<ReturnType<typeof api.GetVMExtraDevices>>
type USBStatus = Awaited<ReturnType<typeof api.GetVMUSB>>

// Known iPhone/iPad PIDs for generic product names. Other Apple devices share
// the 12xx range, including Apple TV and iPods. https://usb-ids.gowdy.us/read/UD/05ac
const mobilePIDs = new Set([
  '1290', '1292', '1294', '1297', '129a', '129c', '129d', '129f',
  '12a0', '12a1', '12a2', '12a3', '12a4', '12a5', '12a6', '12a8', '12a9', '12ab', '12ac',
])

function isAppleMobileDevice(id: string, name: string) {
  const match = /^05ac:([0-9a-f]{4})$/i.exec(id)
  if (!match || /keyboard|trackpad|mouse|battery case|键盘|触控板|鼠标/i.test(name)) return false
  return /iphone|ipad/i.test(name) || mobilePIDs.has(match[1].toLowerCase())
}

interface USBDescriptionProps {
  device: USBStatus['devices'][number]
  locale: Locale
  windowsRuntime: boolean
  onError: (message: string) => void
}

export function USBDescription({ device, locale, windowsRuntime, onError }: USBDescriptionProps) {
  const { id, name, notes } = device
  return <>
    {[id, notes].filter(Boolean).join(' · ')}
    {windowsRuntime && isAppleMobileDevice(id, name) && <div className="warn-text">
      {t(locale, 'usbIOSCompatibility')}{' '}
      <button type="button" className="link-btn"
        onClick={() => api.OpenURL(`${REPO_URL}/issues/31`).catch((e) => onError(parseAppError(e).summary))}>
        {t(locale, 'usbIOSKnownIssue')}
      </button>
    </div>}
  </>
}

function nextSubnet(devices: Devices) {
  for (let n = 3; n <= 255; n++) {
    const subnet = `10.0.${n}.0/24`
    if (!devices.some((d) => d.value === subnet)) return subnet
  }
  return ''
}

export function ExtraDevices({ name, locale, running, windowsRuntime, fyrunEngine = false, disabled, stagedDirty, onBusy, onSaved }: Props) {
  const tr = (key: I18nKey) => t(locale, key)
  const [devices, setDevices] = useState<Devices | null>(null)
  const [subnet, setSubnet] = useState('')
  const [size, setSize] = useState(64)
  const [image, setImage] = useState('')
  const [error, setError] = useState('')
  const [usb, setUSB] = useState<USBStatus>()
  const [usbError, setUSBError] = useState('')
  const [confirmUSB, setConfirmUSB] = useState('')
  const locked = disabled || stagedDirty
  const reason = running ? tr('bridgeStopFirst') : stagedDirty ? tr('bridgeSaveOther') : undefined
  const stoppedOnly = { disabled: locked || running || !devices, reason }

  useEffect(() => {
    if (fyrunEngine) {
      setDevices([])
      return
    }
    let active = true
    api.GetVMExtraDevices(name).then((items) => {
      if (active) {
        setDevices(items ?? [])
        setSubnet(nextSubnet(items ?? []))
      }
    }).catch((e) => { if (active) setError(parseAppError(e).summary) })
    return () => { active = false }
  }, [name, fyrunEngine])

  const change = async (action: 'disk' | 'new-disk' | 'nat' | 'detach', value: string) => {
    if (stoppedOnly.disabled) return
    onBusy(true)
    setError('')
    try {
      const items = await api.ChangeVMExtraDevice(name, action, value) ?? []
      setDevices(items)
      if (action === 'nat') setSubnet(nextSubnet(items))
      if (action === 'disk') setImage('')
      onSaved?.()
    } catch (e) {
      setError(parseAppError(e).summary)
    } finally {
      onBusy(false)
    }
  }

  const pick = async () => {
    setError('')
    try {
      setImage(await api.PickFile(tr('extraDiskPick'), '*.qcow2;*.raw;*.img'))
    } catch (e) {
      setError(parseAppError(e).summary)
    }
  }

  const updateUSB = async (id?: string, selected = false) => {
    if (locked) return
    onBusy(true)
    setUSBError('')
    setConfirmUSB('')
    try {
      setUSB(id ? await api.SetVMUSB(name, id, selected) : await api.GetVMUSB(name))
      if (id) onSaved?.()
    } catch (e) {
      // A runtime can save the next-boot selection before live hotplug fails.
      setUSB(undefined)
      setUSBError(parseAppError(e).summary)
    } finally {
      onBusy(false)
    }
  }

  const rows = (kind: 'disk' | 'nat') => devices?.filter((d) => d.kind === kind).map((d) => (
    <SetRow key={d.id} {...stoppedOnly}
      title={kind === 'nat' ? 'VirtIO · NAT' : `NVMe · ${d.format?.toUpperCase()}`}
      desc={<span className="mono path-text">{d.value}</span>}
      control={<Button onClick={() => change('detach', d.id)}>{tr('extraDetach')}</Button>} />
  ))

  return <>
    {!fyrunEngine && <>
      <SetGroup title={tr('extraDisks')} note={tr('extraDiskHint')}>
        {rows('disk')}
        <SetRow {...stoppedOnly} title={tr('diskSize')} control={<div className="hstack">
          <NumberField label={tr('diskSize')} min={1} max={65536} value={size} unit="GB" onChange={setSize} />
          <Button onClick={() => change('new-disk', `${size}G`)}>{tr('extraDiskNew')}</Button>
        </div>} />
        <SetRow {...stoppedOnly} title="QCOW2 / RAW" desc={image && <span className="mono path-text">{image}</span>}
          control={<Button onClick={pick}>{tr('extraDiskPick')}</Button>}
          block={image && <div className="stack-2">
            <div className="warn-text">{tr('extraDiskConfirm')}</div>
            <div className="hstack">
              <Button onClick={() => setImage('')}>{tr('cancel')}</Button>
              <Button variant="primary" onClick={() => change('disk', image)}>{tr('confirm')}</Button>
            </div>
          </div>} />
      </SetGroup>
      {error && <div className="notice notice-error" role="alert">{error}</div>}
      <SetGroup title={tr('extraNAT')} note={tr('extraNATHint')}>
        {rows('nat')}
        <SetRow {...stoppedOnly} title={tr('extraSubnet')} control={<div className="hstack">
          <input className="input rg-p-input mono input-compact" aria-label={tr('extraSubnet')}
            value={subnet} spellCheck={false} onChange={(e) => setSubnet(e.target.value)} />
          <Button disabled={!subnet.trim()} onClick={() => change('nat', subnet)}>{tr('extraNATAdd')}</Button>
        </div>} />
      </SetGroup>
    </>}
    <SetGroup title={tr('usbDevices')} note={tr(fyrunEngine ? 'usbDeviceFyRunHint' : 'usbDeviceHint')}>
      <SetRow title={tr('usbList')} error={usbError} disabled={locked} reason={stagedDirty ? tr('bridgeSaveOther') : undefined}
        desc={usb && (usb.message || (!usb.devices?.length && tr('usbEmpty')))}
        control={<Button onClick={() => updateUSB()}>{tr(usb ? 'refresh' : 'usbList')}</Button>} />
      {usb?.devices?.map((d, i) => <SetRow key={`${d.id}-${i}`} title={d.name}
        desc={<USBDescription device={d} locale={locale} windowsRuntime={windowsRuntime} onError={setUSBError} />}
        disabled={locked || d.ambiguous}
        reason={d.ambiguous ? tr('usbDuplicate') : undefined}
        control={<Button onClick={() => d.selected ? updateUSB(d.id, false) : setConfirmUSB(d.id)}>
          {tr(d.selected ? 'usbRelease' : 'usbSelect')}
        </Button>}
        block={confirmUSB === d.id && <div className="stack-2">
          <div className="warn-text">{tr('usbConfirm')}</div>
          <div className="hstack">
            <Button onClick={() => setConfirmUSB('')}>{tr('cancel')}</Button>
            <Button variant="primary" onClick={() => updateUSB(d.id, true)}>{tr('confirm')}</Button>
          </div>
        </div>} />)}
    </SetGroup>
  </>
}
