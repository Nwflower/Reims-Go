import * as Dialog from '@radix-ui/react-dialog'
import { X } from 'lucide-react'
import React, { useEffect } from 'react'
import '../../i18n/domains/settings.gen'
import { I18nKey, t } from '../../i18n'
import { isShortcut } from '../../lib/shortcuts'
import type { LogLine } from '../../lib/logs'
import type { HostReport, Locale, PendingChange, VMBusyAction, VMDetail, VMInfo, VMStats } from '../../types'
import { Button, IconButton } from '../../ui/controls'
import { useRestoreFocus } from '../../ui/dialog'
import { Segmented } from '../../ui/settings'
import type { ToastInput } from '../../ui/toast'
import type { useHostDNS } from './hostDNS'
import { VMActivityTab } from './VMActivityTab'
import { VMInspectorConfig } from './VMInspectorConfig'

export type InspectorTab = 'config' | 'snaps' | 'activity' | 'details'

interface Props {
  locale: Locale
  driverID: string
  vmName: string
  shownName: string
  isMacOSDriver: boolean
  detail: VMDetail | null
  detailStale?: boolean
  stats: VMStats | null
  vmInfo?: VMInfo | null
  host: HostReport
  running: boolean
  suspended: boolean
  installing: boolean
  pending: PendingChange[]
  fixedModeSupported: boolean
  guestToolsConnected: boolean
  hostDNS: ReturnType<typeof useHostDNS>
  canUseHostDNS: boolean
  busyAction?: VMBusyAction
  preventSleepBusy?: boolean
  logLines: LogLine[]
  exportingDiagnostics: boolean
  tab: InspectorTab
  onTabChange: (tab: InspectorTab) => void
  focusRequest?: { field: 'cpu' | 'mem' | 'gfx'; seq: number } | null
  drawerOpen: boolean
  collapsed?: boolean
  onCloseDrawer: () => void
  detailsContent: React.ReactNode
  snapshotsContent: React.ReactNode
  onCopy: (text: string) => void
  onTypeText: (text: string) => void
  onTogglePreventSleep: (enabled: boolean) => Promise<void> | void
  onOpenAdvancedSettings: () => void
  onRetryDetail?: () => void
  onSaved: () => void
  onRestart: () => void
  onExportDiagnostics: () => void
  onOpenRawLogsDrawer: () => void
  onToast: (toast: ToastInput) => void
  onError: (title: string, e: unknown) => void
}

// Keep VM drafts alive when the narrow layout mounts or dismisses the modal.
export const VMInspector: React.FC<Props> = (props) => (
  props.isMacOSDriver ? (
    <VMInspectorConfig key={`${props.driverID}:${props.vmName}`} {...props}>
      {(config) => <InspectorPanel {...props} config={config} />}
    </VMInspectorConfig>
  ) : <InspectorPanel {...props} />
)

function InspectorDrawer({ locale, onClose, children }: {
  locale: Locale
  onClose: () => void
  children: React.ReactNode
}) {
  const restoreFocus = useRestoreFocus()
  return (
    <Dialog.Content
      className="insp-drawer-content"
      aria-describedby={undefined}
      onCloseAutoFocus={restoreFocus}
      onPointerDownOutside={(e) => {
        if (e.target instanceof Element && e.target.closest('.vm-inspector')) e.preventDefault()
      }}
      onKeyDown={(event) => {
        if (isShortcut(event.nativeEvent) && event.key.toLowerCase() === 'i') {
          event.preventDefault()
          onClose()
        }
      }}
    >
      <div className="insp-drawer-head">
        <Dialog.Title asChild><span className="insp-drawer-title">{t(locale, 'inspectorDrawerTitle')}</span></Dialog.Title>
        <Dialog.Close asChild>
          <IconButton small label={t(locale, 'close')} icon={<X size={14} aria-hidden="true" />} />
        </Dialog.Close>
      </div>
      {children}
    </Dialog.Content>
  )
}

function InspectorPanel({
  locale, driverID, vmName, shownName, isMacOSDriver, detailStale, running, pending, guestToolsConnected,
  logLines, exportingDiagnostics, tab, onTabChange, drawerOpen, collapsed, onCloseDrawer, detailsContent,
  snapshotsContent, onRetryDetail, onExportDiagnostics, onOpenRawLogsDrawer, config,
}: Props & { config?: React.ReactNode }) {
  const tr = (k: I18nKey) => t(locale, k)

  const tabs = [
    ...(isMacOSDriver ? [{ value: 'config', label: tr('inspectorTabConfig') }] : []),
    ...(snapshotsContent ? [{ value: 'snaps', label: tr('inspectorTabSnapshots') }] : []),
    { value: 'activity', label: tr('inspectorTabActivity') },
    { value: 'details', label: tr('inspectorTabDetails') },
  ]
  const effectiveTab: InspectorTab = tabs.some(({ value }) => value === tab) ? tab : 'details'
  useEffect(() => {
    if (!drawerOpen) return
    const query = window.matchMedia('(max-width: 1120px)')
    const closeOnDesktop = () => { if (!query.matches) onCloseDrawer() }
    closeOnDesktop()
    query.addEventListener('change', closeOnDesktop)
    return () => query.removeEventListener('change', closeOnDesktop)
  }, [drawerOpen, onCloseDrawer])

  const content = (
    <>
      <div className="insp-tabs-wrap">
        <Segmented
          label={tr('inspectorDrawerTitle')}
          wide
          value={effectiveTab}
          options={tabs}
          onChange={(v) => onTabChange(v as InspectorTab)}
        />
      </div>

      <div className="insp-scroll">
        {isMacOSDriver && detailStale && (
          <div className="notice notice-warn" role="alert" style={{ marginBottom: 10 }}>
            <span className="notice-main">
              <span>{tr('failGeneric')}</span>
            </span>
            {onRetryDetail && <Button variant="ghost" onClick={onRetryDetail}>{tr('refresh')}</Button>}
          </div>
        )}
        {config && <div hidden={effectiveTab !== 'config'}>{config}</div>}

        {effectiveTab === 'snaps' && (
          <div className="insp-pane-stack">{snapshotsContent}</div>
        )}

        {effectiveTab === 'activity' && (
          <VMActivityTab
            key={`${driverID}:${vmName}`}
            locale={locale}
            driverID={driverID}
            vmName={vmName}
            shownName={shownName}
            running={running}
            guestToolsConnected={guestToolsConnected}
            pending={pending}
            logLines={logLines}
            exportingDiagnostics={exportingDiagnostics}
            onExportDiagnostics={onExportDiagnostics}
            onOpenRawLogsDrawer={onOpenRawLogsDrawer}
          />
        )}

        {effectiveTab === 'details' && (
          <div className="insp-pane-stack">{detailsContent}</div>
        )}
      </div>
    </>
  )

  return (
    <Dialog.Root open={drawerOpen} onOpenChange={(open) => { if (!open) onCloseDrawer() }}>
      <Dialog.Overlay className="insp-drawer-scrim" />
      <aside
        tabIndex={-1}
        className={`vm-inspector${drawerOpen ? ' is-drawer-open' : ''}${collapsed ? ' is-collapsed' : ''}`}
        aria-label={tr('inspectorDrawerTitle')}
      >
        {drawerOpen
          ? <InspectorDrawer locale={locale} onClose={onCloseDrawer}>{content}</InspectorDrawer>
          : content}
      </aside>
    </Dialog.Root>
  )
}
