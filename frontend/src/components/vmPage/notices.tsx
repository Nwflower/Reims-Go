import { AlertTriangle, Info, Pause } from 'lucide-react'
import React from 'react'
import { I18nKey, t } from '../../i18n'
import { formatBytes, formatMemory, formatShortTime, pendingChangeText } from '../../lib/format'
import { HostReport, Locale, PendingChange, VMAction, VMBusyAction, VMDetail, VMInfo, VMStats } from '../../types'
import { Button } from '../../ui/controls'

interface Props {
  locale: Locale
  state: string
  canSuspend: boolean
  /** Id the disabled Resume button is described by. */
  resumeHintId: string
  detail: VMDetail | null
  vmInfo?: VMInfo | null
  stats: VMStats | null
  host: HostReport
  pending: PendingChange[]
  busyAction?: VMBusyAction
  onAction: (action: VMAction) => void
  onViewLogs?: () => void
}

const STOCK_REFUSED_RE = /Apple's restore service refused this virtual device(?: \(restore error (-?\d+)\))?; the standard restore did not complete in the measured setup/
const RESTORE_UNFINISHED_RE = /^ARM macOS (?:system restore|installation) did not finish\b/

/** What needs attention on the VM or its host. */
export const VMNotices: React.FC<Props> = ({ locale, state, canSuspend, resumeHintId, detail, vmInfo, stats, host, pending, busyAction, onAction, onViewLogs }) => {
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  const busy = busyAction !== undefined
  const running = state === 'running'
  const suspended = state === 'suspended'

  const dd = vmInfo?.driver_data
  const installStage = typeof dd?.install_stage === 'string' ? dd.install_stage : ''
  const installStepZh = typeof dd?.install_step_zh === 'string' ? dd.install_step_zh.trim() : ''
  const installStepEn = typeof dd?.install_step_en === 'string' ? dd.install_step_en.trim() : ''
  const installPercent = typeof dd?.install_percent === 'number' ? Math.floor(dd.install_percent) : -1
  const installErrorRaw = typeof dd?.install_error === 'string' ? dd.install_error.trim() : ''
  const installNotice = typeof dd?.install_notice === 'string' ? dd.install_notice : ''
  const headlessRestore = dd?.headless_restore === true
  const setupWindowReady = dd?.setup_window_ready === true
  const dataDriveType = host.data_root_drive_type
  const nonSSDDataDrive = dataDriveType === 'hdd' || dataDriveType === 'usb' || dataDriveType === 'removable' || dataDriveType === 'network'
  const isZh = locale.toLowerCase().startsWith('zh')
  const installStepText = (isZh ? (installStepZh || installStepEn) : (installStepEn || installStepZh)) || tr('armInstallPreparing')
  const hasDeterminatePct = installPercent >= 0 && installPercent <= 100
  const isRestoreUnfinished = installErrorRaw !== '' && RESTORE_UNFINISHED_RE.test(installErrorRaw)
  const stockMatch = !isRestoreUnfinished && installErrorRaw ? STOCK_REFUSED_RE.exec(installErrorRaw) : null
  const installErrorTitle = isRestoreUnfinished ? tr('armInstallUnfinishedTitle') : tr('armInstallErrorTitle')
  const installErrorText = dd?.install_error_kind === 'transfer_incomplete' ? tr('armInstallTransferIncomplete') : isRestoreUnfinished
    ? tr('armInstallUnfinishedDesc')
    : stockMatch
      ? (stockMatch[1] ? tr('armInstallErrorStockRefused', { code: stockMatch[1] }) : tr('armInstallErrorStockRefusedNoCode'))
      : installErrorRaw

  return (
    <>
      {dd?.guest_graphics_disabled === true && (
        <div className="notice notice-error" role="alert">
          <span className="notice-main">
            <AlertTriangle size={15} className="notice-icon" aria-hidden="true" />
            <span className="notice-text">
              <span className="notice-title">{tr('guestGraphicsDisabled')}</span>
              <span>{tr('guestGraphicsRemedy')}</span>
            </span>
          </span>
          {onViewLogs && <Button onClick={onViewLogs}>{tr('viewLogs')}</Button>}
        </div>
      )}
      {running && !canSuspend && dd?.fyrun_q35 === true && (
        <div className="notice" role="note">
          <span className="notice-main"><Info size={15} className="notice-icon" aria-hidden="true" />{tr('suspendGPUUnavailable')}</span>
        </div>
      )}
      {installErrorText !== '' && (
        <div className="notice notice-error" role="alert">
          <span className="notice-main">
            <AlertTriangle size={15} className="notice-icon" aria-hidden="true" />
            <span className="notice-text">
              <span className="notice-title">{installErrorTitle}</span>
              <span>{installErrorText}</span>
            </span>
          </span>
          {onViewLogs && (
            <Button onClick={onViewLogs}>{tr('viewLogs')}</Button>
          )}
        </div>
      )}

      {installErrorText === '' && installNotice === 'watchdog_reset' && !running && (
        <div className="notice notice-info">
          <span className="notice-main">
            <Info size={15} className="notice-icon" aria-hidden="true" />
            <span>{tr('armInstallWatchdogNotice')}</span>
          </span>
        </div>
      )}

      {installErrorText === '' && (installStage === 'restore_pending' || installStage === 'restoring' || installStage === 'first_boot') && (
        <div className="notice notice-info" role="status">
          <span className="notice-main">
            <Info size={15} className="notice-icon" aria-hidden="true" />
            <span className="notice-text" style={{ flex: 1 }}>
              <span className="creating-head">
                <span className="notice-title">{tr('armInstallTitle')}</span>
                {hasDeterminatePct && <span className="task-pct mono">{installPercent}%</span>}
              </span>
              {hasDeterminatePct && (
                <span
                  className="progress rg-p-progress creating-progress"
                  role="progressbar"
                  aria-valuemin={0}
                  aria-valuemax={100}
                  aria-valuenow={installPercent}
                  aria-label={tr('armInstallTitle')}
                >
                  <span className="progress-fill" style={{ transform: `scaleX(${Math.max(0, Math.min(1, installPercent / 100))})` }} />
                </span>
              )}
              <span className="notice-sub">{installStepText}</span>
              {headlessRestore && running && <span className="notice-sub">{tr('armInstallHeadlessHint')}</span>}
              {nonSSDDataDrive && (installStage === 'restore_pending' || installStage === 'restoring') && (
                <span className="notice-sub warn-text">{tr('armInstallSlowDiskWarn')}</span>
              )}
            </span>
          </span>
        </div>
      )}

      {installErrorText === '' && installStage === 'setup_assistant' && (
        <div className="notice notice-info" role="status">
          <span className="notice-main">
            <Info size={15} className="notice-icon" aria-hidden="true" />
            <span className="notice-text">
              <span className="notice-title">{tr('armInstallSetupTitle')}</span>
              <span className="notice-sub">
                {setupWindowReady ? tr('armInstallSetupReadyDesc') : tr('armInstallSetupDesc')}
              </span>
            </span>
          </span>
        </div>
      )}
      {state === 'broken' && (
        <div className="notice notice-error" role="alert">
          <span className="notice-main">
            <AlertTriangle size={15} className="notice-icon" aria-hidden="true" />
            <span>{tr('brokenHint')}</span>
          </span>
        </div>
      )}

      {suspended && (() => {
        const suspTime = formatShortTime(Date.parse(detail?.suspend_info?.created_at ?? ''), locale)
        const suspSize = detail?.suspend_info?.vmstate_size
          ? formatBytes(detail.suspend_info.vmstate_size, locale)
          : (detail?.memory ? formatMemory(detail.memory, locale) : '—')
        return (
          <div className="notice notice-info">
            <span className="notice-main">
              <Pause size={15} className="notice-icon" aria-hidden="true" />
              <span className="notice-text">
                <span className="notice-title">{tr('suspendedNoticeTitle')}</span>
                <span className="notice-sub">
                  {suspTime
                    ? tr('suspendedNoticeDescWithTime', { time: suspTime, size: suspSize })
                    : tr('suspendedNoticeDesc', { size: suspSize })}
                </span>
                {!canSuspend && <span id={resumeHintId} className="notice-sub">{tr('resumeUnavailable')}</span>}
              </span>
            </span>
          </div>
        )
      })()}

      {pending.length > 0 && (
        <div className="notice notice-info">
          <span className="notice-main">
            <Info size={15} className="notice-icon" aria-hidden="true" />
            <span className="notice-text">
              <span className="notice-title">{running ? tr('pendingRestartHint') : tr('pendingTitle')}</span>
              <span className="notice-sub">{pending.map((p) => pendingChangeText(locale, p, host)).join(' · ')}</span>
            </span>
          </span>
          {running && (
            <Button busy={busyAction === 'restart'} disabled={busy} onClick={() => onAction('restart')}>
              {tr('restartToApply')}
            </Button>
          )}
        </div>
      )}

      {(host.data_root_drive_type === 'usb' || host.data_root_drive_type === 'removable' || host.data_root_drive_type === 'network') && (
        <div className="notice">
          <span className="notice-main">
            <AlertTriangle size={15} className="notice-icon" aria-hidden="true" />
            <span>{tr('diagExternalDriveWarn', { dir: host.data_root })}</span>
          </span>
        </div>
      )}

      {stats && (stats.disk_backing_depth_warn || (stats.disk_backing_depth ?? 0) >= 2 || stats.disk_backing_broken) && (
        <div className="notice">
          <span className="notice-main">
            <AlertTriangle size={15} className="notice-icon" aria-hidden="true" />
            <span>
              {stats.disk_backing_broken
                ? tr('diagBackingChainBroken', { depth: stats.disk_backing_depth ?? 1 })
                : tr('diagBackingChainWarn', { depth: stats.disk_backing_depth ?? 2 })}
            </span>
          </span>
        </div>
      )}

      {(host.memory_load_pct ?? 0) >= 85 && (
        <div className="notice">
          <span className="notice-main">
            <AlertTriangle size={15} className="notice-icon" aria-hidden="true" />
            <span>{tr('diagHighMemWarn', { pct: host.memory_load_pct ?? 0 })}</span>
          </span>
        </div>
      )}

      {detail && !detail.has_installer && detail.disk_controller === 'ahci' && (
        <div className="notice notice-info">
          <span className="notice-main">
            <Info size={15} className="notice-icon" aria-hidden="true" />
            <span>{tr('diagAhciUpgradeHint')}</span>
          </span>
          <Button busy={busyAction === 'upgradeNVMe'} disabled={busy} onClick={() => onAction('upgradeNVMe')}>
            {tr('upgradeToNVMe')}
          </Button>
        </div>
      )}
    </>
  )
}
