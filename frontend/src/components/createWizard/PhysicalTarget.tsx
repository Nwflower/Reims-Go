import { useState } from 'react'
import { parseAppError, t } from '../../i18n'
import { formatBytes } from '../../lib/format'
import type { CreateOpts, Locale } from '../../types'
import { Button } from '../../ui/controls'
import { SetRow } from '../../ui/settings'
import { api } from '../../wails'

type Candidate = Awaited<ReturnType<typeof api.ListPhysicalInstallDisks>>[number]

export function PhysicalTarget({ locale, opts, supported, onChange }: {
  locale: Locale
  opts: CreateOpts
  supported: boolean
  onChange: (patch: Partial<CreateOpts>) => void
}) {
  const [list, setList] = useState<Candidate[] | null>(null)
  const [selected, setSelected] = useState<Candidate>()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const scan = async () => {
    setBusy(true)
    setList(null)
    setSelected(undefined)
    setError('')
    try {
      setList(await api.ListPhysicalInstallDisks() ?? [])
    } catch (e) {
      setError(parseAppError(e).summary)
    } finally {
      setBusy(false)
    }
  }

  if (opts.physical_disk_id) {
    return <SetRow title={t(locale, 'physicalTarget')} desc={opts.disk}
      control={<Button onClick={() => onChange({ disk: '', disk_mode: 'copy', physical_disk_id: undefined })}>
        {t(locale, 'physicalReset')}
      </Button>} />
  }

  if (!supported) {
    return <SetRow title={t(locale, 'physicalTarget')} desc={t(locale, 'physicalRequiresRuntime')}
      control={<Button disabled>{t(locale, 'physicalList')}</Button>} />
  }

  return <>
    <SetRow title={t(locale, 'physicalTarget')} desc={t(locale, 'physicalHint')} error={error}
      control={<Button busy={busy} onClick={scan}>{t(locale, list ? 'refresh' : 'physicalList')}</Button>}
      block={list?.length === 0 && <div role="status">{t(locale, 'physicalNone')}</div>} />
    {list?.map((disk) => <SetRow key={disk.identity}
      title={disk.device_path} desc={formatBytes(disk.size_bytes, locale)}
      control={<Button onClick={() => setSelected(disk)}>{t(locale, 'physicalList')}</Button>}
      block={selected === disk && <div className="stack-2">
        <div className="notice notice-error" role="alert">{t(locale, 'physicalConfirm')}</div>
        <div className="hstack">
          <Button onClick={() => setSelected(undefined)}>{t(locale, 'cancel')}</Button>
          <Button variant="danger" onClick={() => onChange({
            disk: disk.device_path, disk_mode: 'in-place', physical_disk_id: disk.identity,
          })}>{t(locale, 'physicalUse')}</Button>
        </div>
      </div>} />)}
  </>
}
