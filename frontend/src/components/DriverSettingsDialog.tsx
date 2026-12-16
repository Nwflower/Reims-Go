import { useState } from 'react'
import { parseAppError, t } from '../i18n'
import type { DriverSettings } from '../lib/driverSettings'
import type { Locale } from '../types'
import { Button } from '../ui/controls'
import { Modal } from '../ui/dialog'
import { api } from '../wails'
import { SchemaForm } from './SchemaForm'

interface Props {
  locale: Locale
  settings: DriverSettings
  runnerReady: boolean
  onClose: () => void
  onSaved: () => void
}

export function DriverSettingsDialog({ locale, settings: initial, runnerReady, onClose, onSaved }: Props) {
  const [draft, setDraft] = useState(initial.values)
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState('')
  const changes = Object.fromEntries(Object.keys(initial.values)
    .filter((key) => initial.values[key] !== draft[key]).map((key) => [key, draft[key]]))

  const save = async () => {
    setSaving(true)
    try {
      await api.SetDriverOptions(initial.driverID, initial.name, changes)
      onSaved()
    } catch (e) {
      setError(parseAppError(e).summary)
      setSaving(false)
    }
  }

  return (
    <Modal className="md" title={t(locale, 'settings')} subtitle={initial.name}
      closeLabel={t(locale, 'close')} dismissable={!saving} onClose={onClose}>
      <div className="dialog-body">
        {!runnerReady && <div className="notice notice-warn" role="status">{t(locale, 'diagFindingNivfoldDesc')}</div>}
        {error && <div className="notice notice-error" role="alert">{error}</div>}
        <SchemaForm locale={locale} schema={initial.schema} values={draft} disabled={saving}
          hideFields={initial.hidden} onChange={setDraft} hideGroupHeader />
      </div>
      <div className="dialog-foot">
        <Button variant="ghost" disabled={saving} onClick={onClose}>{t(locale, 'cancel')}</Button>
        <Button variant="primary" busy={saving} disabled={!runnerReady || !Object.keys(changes).length} onClick={save}>
          {t(locale, 'save')}
        </Button>
      </div>
    </Modal>
  )
}
