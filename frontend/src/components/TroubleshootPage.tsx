import { Archive, FileSearch, FolderOpen } from 'lucide-react'
import React, { useState } from 'react'
import '../i18n/domains/settings.gen'
import '../i18n/domains/wizard.gen'
import { I18nKey, t } from '../i18n'
import { hostCapabilities } from '../lib/hostCapabilities'
import {
  isDefaultRuntime,
  isFyRunMacOSActive,
  MIGRATION_GUIDANCE_BLOCKERS,
  migrationBlockerKey,
  resolveFyRunStatus,
} from '../lib/runtimeStatus'
import type { AppState, Locale } from '../types'
import { Button } from '../ui/controls'
import { ConfirmDialog } from '../ui/dialog'
import { Switch } from '../ui/settings'
import { api } from '../wails'
import { FyRunStatusRow } from './RuntimeOnline'

interface Props {
  state: AppState
  locale: Locale
  exportingDiagnostics: boolean
  onExportDiagnostics: () => void
  onOpenLogs: () => void
  onOpenOverview?: () => void
  onRefresh: () => Promise<void>
  onError: (title: string, e: unknown) => void
}

export const TroubleshootPage: React.FC<Props> = ({
  state,
  locale,
  exportingDiagnostics,
  onExportDiagnostics,
  onOpenLogs,
  onRefresh,
  onError,
}) => {
  const tr = (k: I18nKey) => t(locale, k)
  const [savingASLR, setSavingASLR] = useState(false)
  const [quitting, setQuitting] = useState(false)
  const [confirmForceQuit, setConfirmForceQuit] = useState(false)
  const caps = hostCapabilities(state.host)
  const dataRoot = state.config.data_root || state.host.data_root || ''
  const fyrunStatus = resolveFyRunStatus(state.runtimes, state.fyrun, state.host)
  const fyrunActive = isFyRunMacOSActive(state.runtimes, state.active_runtime, state.fyrun)
  const hasLegacyQemu = (state.runtimes ?? []).some(isDefaultRuntime)
    || (!!state.active_runtime && isDefaultRuntime(state.active_runtime))
  const showAslrRow = caps.windows_runtime && (!fyrunActive || hasLegacyQemu || !!state.config.qemu_aslr)

  const openDataRoot = () => {
    if (!dataRoot) return
    api.OpenDataRootFolder().catch((e) => onError(tr('failOpenFolder'), e))
  }

  const toggleASLR = async (enabled: boolean) => {
    setSavingASLR(true)
    try {
      await api.SetQEMUASLR(enabled)
      await onRefresh()
    } catch (e) {
      onError(tr('failGeneric'), e)
    } finally {
      setSavingASLR(false)
    }
  }

  const forceQuit = async () => {
    setConfirmForceQuit(false)
    setQuitting(true)
    try {
      await api.ForceQuitApp()
    } catch (e) {
      setQuitting(false)
      onError(tr('quitFailed'), e)
    }
  }

  return (
    <div className="page troubleshoot-page">
      <header className="troubleshoot-head">
        <h1>{tr('troubleshootTitle')}</h1>
        <span className="troubleshoot-sub">{tr('troubleshootSub')}</span>
      </header>

      <section className="section">
        <div className="section-title">{tr('troubleshootOnceSection')}</div>
        <div className="troubleshoot-grid">
          <div className="troubleshoot-card">
            <span className="tile-badge is-indigo" aria-hidden="true"><Archive size={16} /></span>
            <div className="troubleshoot-card-copy">
              <div className="troubleshoot-card-title">{tr('troubleshootExportTitle')}</div>
              <div className="troubleshoot-card-desc">{tr('troubleshootExportDesc')}</div>
            </div>
            <Button variant="secondary" busy={exportingDiagnostics} onClick={onExportDiagnostics}>
              {tr('troubleshootExportAction')}
            </Button>
          </div>

          <div className="troubleshoot-card">
            <span className="tile-badge is-sky" aria-hidden="true"><FileSearch size={16} /></span>
            <div className="troubleshoot-card-copy">
              <div className="troubleshoot-card-title">{tr('troubleshootLogsTitle')}</div>
              <div className="troubleshoot-card-desc">{tr('troubleshootLogsDesc')}</div>
            </div>
            <Button variant="secondary" onClick={onOpenLogs}>{tr('troubleshootVerboseLogAction')}</Button>
          </div>

          <div className="troubleshoot-card">
            <span className="tile-badge is-amber" aria-hidden="true"><FolderOpen size={16} /></span>
            <div className="troubleshoot-card-copy">
              <div className="troubleshoot-card-title">{tr('troubleshootDataDirTitle')}</div>
              <div className="troubleshoot-card-desc mono path-text" title={dataRoot}>{dataRoot || '—'}</div>
            </div>
            <Button variant="secondary" disabled={!dataRoot} onClick={openDataRoot}>
              {tr('troubleshootDataDirAction')}
            </Button>
          </div>
        </div>
      </section>

      {caps.windows_runtime && fyrunStatus.reported && (
        <section className="section">
          <div className="section-title">{tr('troubleshootFyRunSection')}</div>
          <div className="list">
            <FyRunStatusRow locale={locale} installed={state.runtimes} fyrun={state.fyrun} host={state.host} />
            <div className="row">
              <div className="row-main">
                <div className="row-title">{tr('troubleshootFyRunMigrationTitle')}</div>
                <div className="row-sub">{tr('troubleshootFyRunMigrationDesc')}</div>
                <div className="row-sub">
                  {MIGRATION_GUIDANCE_BLOCKERS.map((code) => tr(migrationBlockerKey(code))).join(' · ')}
                </div>
              </div>
            </div>
          </div>
        </section>
      )}

      {showAslrRow && (
        <section className="section">
          <div className="section-title">{tr('troubleshootCompatSection')}</div>
          <div className="list">
            <div className="row">
              <div className="row-main">
                <div className="row-title">{tr('troubleshootAslrTitle')}</div>
                <div className="row-sub">{tr(fyrunStatus.reported ? 'troubleshootAslrLegacyDesc' : 'troubleshootAslrDesc')}</div>
              </div>
              <div className="row-right">
                <Switch
                  label={tr('troubleshootAslrTitle')}
                  checked={!!state.config.qemu_aslr}
                  disabled={savingASLR}
                  onChange={(v) => void toggleASLR(v)}
                />
              </div>
            </div>
          </div>
        </section>
      )}

      <div className="troubleshoot-danger-card">
        <div className="row-main">
          <div className="row-title">{tr('troubleshootForceQuitTitle')}</div>
          <div className="row-sub">{tr('troubleshootForceQuitDesc')}</div>
        </div>
        <Button variant="danger-outline" busy={quitting} onClick={() => setConfirmForceQuit(true)}>
          {tr('troubleshootForceQuitBtn')}
        </Button>
      </div>

      {confirmForceQuit && (
        <ConfirmDialog
          tone="danger"
          title={tr('troubleshootForceQuitTitle')}
          description={tr('troubleshootForceQuitDesc')}
          cancelLabel={tr('cancel')}
          confirmLabel={tr('troubleshootForceQuitBtn')}
          onCancel={() => setConfirmForceQuit(false)}
          onConfirm={() => void forceQuit()}
        />
      )}
    </div>
  )
}
