import { useState } from 'react'
import { parseAppError, t } from '../i18n'
import type { DriverSettings } from '../lib/driverSettings'
import type { Locale } from '../types'
import { Button } from '../ui/controls'
import { Modal } from '../ui/dialog'
import { api } from '../wails'
import { SchemaForm } from './SchemaForm'
import { useVMPluginSettings, VMAllPluginSettings } from './vmSettings/plugins'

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
  const pluginSettings = useVMPluginSettings(initial.key, setError)
  const hasDriverFields = !!initial.schema && Object.keys(initial.values).length > 0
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
        {hasDriverFields && !runnerReady && <div className="notice notice-warn" role="status">{t(locale, 'diagFindingNivfoldDesc')}</div>}
        {hasDriverFields && initial.running && <div className="notice notice-info" role="status">{`${t(locale, 'state_running')} · ${t(locale, 'effectNextStart')}`}</div>}
        {error && <div className="notice notice-error" role="alert">{error}</div>}
        {hasDriverFields && initial.schema && (
          <SchemaForm locale={locale} schema={initial.schema} values={draft} disabled={saving || !initial.canEditDriver}
            hideFields={initial.hidden} onChange={setDraft} hideGroupHeader />
        )}
        <VMAllPluginSettings locale={locale} state={pluginSettings} />
      </div>
      <div className="dialog-foot">
        {initial.canEditDriver ? (
          <>
            <Button variant="ghost" disabled={saving} onClick={onClose}>{t(locale, 'cancel')}</Button>
            <Button variant="primary" busy={saving} disabled={!runnerReady || !Object.keys(changes).length} onClick={save}>
              {t(locale, 'save')}
            </Button>
          </>
        ) : (
          <Button variant="primary" disabled={saving} onClick={onClose}>{t(locale, 'close')}</Button>
        )}
      </div>
    </Modal>
  )
}
