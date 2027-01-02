import React, { useCallback, useEffect, useState } from 'react'
import { I18nKey, parseAppError, t } from '../i18n'
import {
  canExecuteFyRunMigration,
  fyRunMigrationNeedsAction,
  migrateVMToFyRun,
  preflightFyRunMigration,
  rollbackFyRunMigration,
  type FyRunMigrationReport,
} from '../lib/fyrunMigration'
import { migrationBlockerKey } from '../lib/runtimeStatus'
import type { Locale } from '../types'
import { Button } from '../ui/controls'
import { Modal } from '../ui/dialog'

interface Props {
  locale: Locale
  name: string
  displayName?: string
  autoStart?: boolean
  onClose: () => void
  onMigrated: (startAfter: boolean) => void
  onRolledBack: () => void
  onError: (title: string, err: unknown) => void
}

export const FyRunMigrateDialog: React.FC<Props> = ({
  locale,
  name,
  displayName,
  autoStart = false,
  onClose,
  onMigrated,
  onRolledBack,
  onError,
}) => {
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  const label = displayName || name

  const [report, setReport] = useState<FyRunMigrationReport | null>(null)
  const [loading, setLoading] = useState(true)
  const [loadError, setLoadError] = useState('')
  const [discardSuspend, setDiscardSuspend] = useState(false)
  const [upgradeNVMe, setUpgradeNVMe] = useState(false)
  const [busyMode, setBusyMode] = useState<'idle' | 'migrate' | 'rollback'>('idle')

  const loadPreflight = useCallback(async () => {
    setLoading(true)
    setLoadError('')
    try {
      const rep = await preflightFyRunMigration(name)
      setReport(rep)
      setDiscardSuspend(false)
      setUpgradeNVMe(Boolean(rep.needs_storage_bus_nvme && !rep.mid_install_sata))
    } catch (e) {
      setReport(null)
      setLoadError(parseAppError(e).summary)
    } finally {
      setLoading(false)
    }
  }, [name])

  useEffect(() => {
    void loadPreflight()
  }, [loadPreflight])

  const busy = busyMode !== 'idle'
  const needsAction = report ? fyRunMigrationNeedsAction(report) : false
  const canSubmit = canExecuteFyRunMigration(report, {
    discardLegacySuspend: discardSuspend,
    upgradeNVMe,
  })

  const handleMigrate = async () => {
    if (!report || busy) return
    if (!needsAction) {
      onMigrated(autoStart)
      return
    }
    setBusyMode('migrate')
    try {
      await migrateVMToFyRun(name, {
        discardLegacySuspend: discardSuspend,
        upgradeNVMe,
      })
      onMigrated(autoStart)
    } catch (e) {
      onError(tr('failFyRunMigrate'), e)
      await loadPreflight()
    } finally {
      setBusyMode('idle')
    }
  }

  const handleRollback = async () => {
    if (!report?.opencore_backup_exists || busy) return
    setBusyMode('rollback')
    try {
      await rollbackFyRunMigration(name)
      onRolledBack()
      await loadPreflight()
    } catch (e) {
      onError(tr('failFyRunRollback'), e)
    } finally {
      setBusyMode('idle')
    }
  }

  const openCoreText = (rep: FyRunMigrationReport) => {
    switch (rep.opencore_state) {
      case 'ready': return tr('fyrunMigrateOCReady')
      case 'needs_upgrade': return tr('fyrunMigrateOCNeedsUpgrade')
      case 'custom_efi': return tr('fyrunMigrateOCCustom')
      default: return tr('fyrunMigrateOCInvalid')
    }
  }

  const diskText = (rep: FyRunMigrationReport) => {
    if (rep.disk?.incompatible_zstd) return tr('fyrunMigrateDiskZstd')
    if (rep.disk?.compatible && rep.disk?.valid) {
      return tr('fyrunMigrateDiskOk', { format: rep.disk.format || 'qcow2' })
    }
    switch (rep.disk?.failure) {
      case 'missing': return tr('fyrunMigrateDiskMissing')
      case 'physical': return tr('fyrunMigrateDiskPhysical')
      case 'format': return tr('fyrunMigrateDiskFormat')
      case 'snapshot_text': return tr('fyrunMigrateDiskSnapshot')
      case 'inspect': return tr('fyrunMigrateDiskInspect')
      case 'check': return tr('fyrunMigrateDiskCheck')
      default: return tr('fyrunMigrateDiskError')
    }
  }

  const busText = (rep: FyRunMigrationReport) => {
    const bus = (rep.storage_bus || 'nvme').toUpperCase()
    if (!rep.needs_storage_bus_nvme) return tr('fyrunMigrateBusNVMe')
    if (rep.mid_install_sata) return tr('fyrunMigrateBusMidInstall', { bus })
    return tr('fyrunMigrateBusUpgradeable', { bus })
  }

  const blockers = report?.blockers ?? []

  return (
    <Modal
      title={tr('fyrunMigrateTitle', { name: label })}
      closeLabel={tr('close')}
      onClose={busy ? () => {} : onClose}
    >
      <div className="stack-3" style={{ padding: 'var(--sp-4)', fontSize: 'var(--fs-13)', color: 'var(--text-2)' }}>
        <p style={{ margin: 0 }}>{tr('fyrunMigrateDesc')}</p>

        {loading && (
          <div className="notice">{tr('fyrunMigrateChecking')}</div>
        )}

        {!loading && loadError && (
          <div className="notice notice-error" role="alert">{loadError}</div>
        )}

        {!loading && report && (
          <>
            {report.actions?.includes('remove_legacy_wireless') && (
              <div className="notice">{tr('fyrunMigrateWireless')}</div>
            )}
            {!needsAction && (
              <div className="notice">{tr('fyrunMigrateReadyNotice')}</div>
            )}

            <div className="stack-2" style={{ padding: 'var(--sp-3)', borderRadius: 'var(--r-2)', background: 'var(--surface-2)', border: '1px solid var(--border)' }}>
              <div><strong>{tr('fyrunMigrateFieldOpenCore')}：</strong>{openCoreText(report)}</div>
              <div><strong>{tr('fyrunMigrateFieldDisk')}：</strong>{diskText(report)}</div>
              <div><strong>{tr('fyrunMigrateFieldBus')}：</strong>{busText(report)}</div>
              <div>
                <strong>{tr('fyrunMigrateFieldBackup')}：</strong>
                {report.opencore_backup_exists ? tr('fyrunMigrateBackupPresent') : tr('fyrunMigrateBackupWillCreate')}
              </div>
            </div>

            {blockers.length > 0 && (
              <div className="notice notice-error" role="alert">
                <div style={{ fontWeight: 600, marginBottom: 'var(--sp-1)' }}>{tr('fyrunMigrateBlockersTitle')}</div>
                <ul style={{ margin: 0, paddingLeft: '18px' }}>
                  {blockers.map((b, idx) => (
                    <li key={`${b.code}-${idx}`}>
                      {b.code === 'disk_incompatible' ? diskText(report) : tr(migrationBlockerKey(b))}
                      {b.message && (
                        <details>
                          <summary>{tr('fyrunMigrateDetails')}</summary>
                          <div style={{ overflowWrap: 'anywhere' }}>{b.message}</div>
                        </details>
                      )}
                    </li>
                  ))}
                </ul>
              </div>
            )}

            {report.legacy_suspend && (
              <label className="choice">
                <input
                  type="checkbox"
                  checked={discardSuspend}
                  disabled={busy}
                  onChange={(e) => setDiscardSuspend(e.target.checked)}
                />
                {tr('fyrunMigrateDiscardSuspend')}
              </label>
            )}

            {report.needs_storage_bus_nvme && !report.mid_install_sata && (
              <label className="choice">
                <input
                  type="checkbox"
                  checked={upgradeNVMe}
                  disabled={busy}
                  onChange={(e) => setUpgradeNVMe(e.target.checked)}
                />
                {tr('fyrunMigrateUpgradeNVMe')}
              </label>
            )}

            {busyMode === 'migrate' && (
              <div className="notice">{tr('fyrunMigrateWorking')}</div>
            )}
            {busyMode === 'rollback' && (
              <div className="notice">{tr('fyrunMigrateRollingBack')}</div>
            )}
          </>
        )}
      </div>

      <div className="dialog-foot">
        <span className="hstack">
          {report?.opencore_backup_exists && (
            <Button
              variant="ghost"
              busy={busyMode === 'rollback'}
              disabled={busy || loading}
              onClick={handleRollback}
            >
              {tr('fyrunMigrateBtnRollback')}
            </Button>
          )}
          {!loading && (
            <Button variant="ghost" disabled={busy} onClick={() => { void loadPreflight() }}>
              {tr('fyrunMigrateBtnRecheck')}
            </Button>
          )}
        </span>
        <span className="hstack">
          <Button variant="ghost" disabled={busy} onClick={onClose}>{tr('cancel')}</Button>
          {report && (!needsAction && autoStart ? (
            <Button variant="primary" disabled={busy || loading} onClick={handleMigrate}>
              {tr('fyrunMigrateBtnLaunchNow')}
            </Button>
          ) : needsAction ? (
            <Button
              variant="primary"
              busy={busyMode === 'migrate'}
              disabled={busy || loading || !canSubmit}
              onClick={handleMigrate}
            >
              {tr(autoStart ? 'fyrunMigrateBtnStart' : 'fyrunMigrateBtnOnly')}
            </Button>
          ) : null)}
        </span>
      </div>
    </Modal>
  )
}
