import { FolderOpen } from 'lucide-react'
import React, { useState } from 'react'
import { I18nKey, t } from '../i18n'
import { AppState, Locale } from '../types'
import { Button } from '../ui/controls'
import { api } from '../wails'

interface Props {
  locale: Locale
  status: AppState['data_root_status']
  /** Localized reason from the backend (dataroot.Error). */
  message: string
  /** The folder changed or reopened; the app reloads its state. */
  onChanged: () => void
  onError: (title: string, e: unknown) => void
}

/**
 * Shown instead of the workspace while the data folder is open read-only
 * (written by a newer release, damaged version record, failed or concurrent
 * upgrade). Nothing in the folder has been changed; the user can repair it,
 * try again, or pick another folder.
 */
export const DataRootReadOnly: React.FC<Props> = ({ locale, status, message, onChanged, onError }) => {
  const tr = (k: I18nKey) => t(locale, k)
  const [busy, setBusy] = useState<'' | 'repair' | 'retry' | 'choose'>('')

  const run = async (kind: 'repair' | 'retry' | 'choose', fn: () => Promise<unknown>) => {
    setBusy(kind)
    try {
      await fn()
      onChanged()
    } catch (e) {
      onError(tr('failGeneric'), e)
    } finally {
      setBusy('')
    }
  }

  const choose = () => run('choose', async () => {
    const dir = await api.PickDirectory(tr('dataRootChooseTitle'))
    if (dir) await api.SetDataRoot(dir)
  })

  const canRepair = status.reason === 'damaged'
  const canRetry = status.reason === 'busy' || status.reason === 'migration_failed'

  return (
    <div className="setup">
      <div className="setup-card">
        <div className="setup-head">
          <h1>{tr('dataRootReadOnlyTitle')}</h1>
          <p>{message}</p>
        </div>
        <div className="list">
          <div className="row">
            <div className="row-main">
              <div className="row-title">{tr('dataRootReadOnlyFolder')}</div>
              <div className="row-sub mono selectable">{status.dir}</div>
            </div>
          </div>
        </div>
        {status.detail && (
          <details className="dataroot-detail">
            <summary>{tr('dataRootReadOnlyDetail')}</summary>
            <pre className="mono selectable">{status.detail}</pre>
          </details>
        )}
        <div className="setup-foot">
          <span className="hstack">
            {canRepair && (
              <Button busy={busy === 'repair'} disabled={!!busy} onClick={() => void run('repair', () => api.ReopenDataRoot(true))}>
                {tr('dataRootRepair')}
              </Button>
            )}
            {canRetry && (
              <Button busy={busy === 'retry'} disabled={!!busy} onClick={() => void run('retry', () => api.ReopenDataRoot(false))}>
                {tr('dataRootRetry')}
              </Button>
            )}
          </span>
          <Button variant="primary" icon={<FolderOpen size={14} aria-hidden="true" />} busy={busy === 'choose'} disabled={!!busy} onClick={() => void choose()}>
            {tr('dataRootChooseOther')}
          </Button>
        </div>
      </div>
    </div>
  )
}
