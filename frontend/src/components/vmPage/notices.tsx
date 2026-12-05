import { AlertTriangle, Info, Pause } from 'lucide-react'
import React from 'react'
import { I18nKey, t } from '../../i18n'
import { formatBytes, formatMemory, formatShortTime, pendingChangeText } from '../../lib/format'
import { HostReport, Locale, PendingChange, VMAction, VMBusyAction, VMDetail, VMStats } from '../../types'
import { Button } from '../../ui/controls'

interface Props {
  locale: Locale
  state: string
  canSuspend: boolean
  /** Id the disabled Resume button is described by. */
  resumeHintId: string
  detail: VMDetail | null
  stats: VMStats | null
  host: HostReport
  pending: PendingChange[]
  busyAction?: VMBusyAction
  onAction: (action: VMAction) => void
}

/** What needs attention on the VM or its host. */
export const VMNotices: React.FC<Props> = ({ locale, state, canSuspend, resumeHintId, detail, stats, host, pending, busyAction, onAction }) => {
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  const busy = busyAction !== undefined
  const running = state === 'running'
  const suspended = state === 'suspended'
  return (
    <>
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
