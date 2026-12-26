import { X } from 'lucide-react'
import React, { useEffect, useRef } from 'react'
import '../../i18n/domains/settings.gen'
import { I18nKey, t } from '../../i18n'
import { hasVisibleDialog } from '../../lib/dialogState'
import type { LogLine } from '../../lib/logs'
import type { HostReport, Locale, PendingChange, VMBusyAction, VMDetail, VMInfo, VMStats } from '../../types'
import { Button, IconButton } from '../../ui/controls'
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

const DRAWER_QUERY = '(max-width: 1120px)'
const FOCUSABLE = 'a[href], button:not(:disabled), input:not(:disabled), select:not(:disabled), textarea:not(:disabled), [tabindex]:not([tabindex="-1"])'

// Keep VMInspectorConfig and all inspector tabs mounted in one stable tree
// position so toggling the narrow slide-over drawer never discards drafts or
// resets snapshot/activity busy state.
export const VMInspector: React.FC<Props> = (props) => (
  props.isMacOSDriver ? (
    <VMInspectorConfig key={`${props.driverID}:${props.vmName}`} {...props}>
      {(config) => <InspectorPanel {...props} config={config} />}
    </VMInspectorConfig>
  ) : <InspectorPanel {...props} />
)

function useInspectorDrawer(asideRef: React.RefObject<HTMLElement | null>, open: boolean, onClose: () => void) {
  const prevFocusRef = useRef<HTMLElement | null>(null)
  const wasOpenRef = useRef(false)

  useEffect(() => {
    const isOverlay = typeof window !== 'undefined' && window.matchMedia(DRAWER_QUERY).matches
    if (open && !wasOpenRef.current) {
      prevFocusRef.current = document.activeElement instanceof HTMLElement ? document.activeElement : null
      if (isOverlay) {
        requestAnimationFrame(() => {
          const root = asideRef.current
          if (!root) return
          const first = root.querySelector<HTMLElement>(FOCUSABLE)
          ;(first ?? root).focus({ preventScroll: true })
        })
      }
    } else if (!open && wasOpenRef.current) {
      const prev = prevFocusRef.current
      prevFocusRef.current = null
      if (prev?.isConnected) prev.focus({ preventScroll: true })
    }
    wasOpenRef.current = open
  }, [asideRef, open])

  useEffect(() => {
    if (!open) return
    const query = window.matchMedia(DRAWER_QUERY)
    const closeOnDesktop = () => { if (!query.matches) onClose() }
    closeOnDesktop()
    query.addEventListener('change', closeOnDesktop)

    const onKeyDown = (e: KeyboardEvent) => {
      if (hasVisibleDialog() || e.defaultPrevented) return
      if (e.key === 'Escape') {
        e.preventDefault()
        e.stopPropagation()
        onClose()
        return
      }
      if (e.key !== 'Tab' || !query.matches) return
      const root = asideRef.current
      if (!root) return
      const focusables = Array.from(root.querySelectorAll<HTMLElement>(FOCUSABLE))
        .filter((el) => el.offsetParent !== null)
      if (focusables.length === 0) return
      const first = focusables[0]
      const last = focusables[focusables.length - 1]
      const active = document.activeElement as HTMLElement | null
      if (e.shiftKey) {
        if (!active || active === first || !root.contains(active)) {
          e.preventDefault()
          last.focus()
        }
      } else if (!active || active === last || !root.contains(active)) {
        e.preventDefault()
        first.focus()
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => {
      query.removeEventListener('change', closeOnDesktop)
      window.removeEventListener('keydown', onKeyDown)
    }
  }, [asideRef, open, onClose])
}

function InspectorPanel({
  locale, driverID, vmName, shownName, isMacOSDriver, detailStale, running, pending, guestToolsConnected,
  logLines, exportingDiagnostics, tab, onTabChange, drawerOpen, collapsed, onCloseDrawer, detailsContent,
  snapshotsContent, onRetryDetail, onExportDiagnostics, onOpenRawLogsDrawer, config,
}: Props & { config?: React.ReactNode }) {
  const tr = (k: I18nKey) => t(locale, k)
  const asideRef = useRef<HTMLElement>(null)

  const tabs = [
    ...(isMacOSDriver ? [{ value: 'config', label: tr('inspectorTabConfig') }] : []),
    ...(snapshotsContent ? [{ value: 'snaps', label: tr('inspectorTabSnapshots') }] : []),
    { value: 'activity', label: tr('inspectorTabActivity') },
    { value: 'details', label: tr('inspectorTabDetails') },
  ]
  const effectiveTab: InspectorTab = tabs.some(({ value }) => value === tab) ? tab : 'details'
  useInspectorDrawer(asideRef, drawerOpen, onCloseDrawer)

  return (
    <>
      {drawerOpen && <div className="insp-drawer-scrim" aria-hidden="true" onClick={onCloseDrawer} />}
      <aside
        ref={asideRef}
        tabIndex={-1}
        className={`vm-inspector${drawerOpen ? ' is-drawer-open' : ''}${collapsed ? ' is-collapsed' : ''}`}
        aria-label={tr('inspectorDrawerTitle')}
      >
        <div className="insp-drawer-head">
          <span className="insp-drawer-title">{tr('inspectorDrawerTitle')}</span>
          <IconButton small label={tr('close')} icon={<X size={14} aria-hidden="true" />} onClick={onCloseDrawer} />
        </div>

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
      </aside>
    </>
  )
}
