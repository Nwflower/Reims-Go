import { Code2, Copy, MonitorPlay, Pencil, Terminal } from 'lucide-react'
import React, { useEffect, useState } from 'react'
import { I18nKey, t } from '../../i18n'
import { EndpointAction, endpointActions, endpointKey, orderEndpoints, secondaryEndpointActions } from '../../lib/endpoints'
import { Locale, VMEndpoint } from '../../types'
import { api } from '../../wails'
import { Button } from '../../ui/controls'
import { HostIcon } from '../../ui/themeVisuals'

/** The built-in icon of an endpoint kind; each is themeable by name. */
export function endpointIcon(kind: string, size: number): React.ReactNode {
  return kind === 'vmconnect' || kind === 'rdp'
    ? <HostIcon name="remote-desktop"><MonitorPlay size={size} aria-hidden="true" /></HostIcon>
    : <HostIcon name="terminal"><Terminal size={size} aria-hidden="true" /></HostIcon>
}

/** A short, user-facing description of where an endpoint points. */
function endpointDetail(ep: VMEndpoint): string {
  switch (ep.kind) {
    case 'ssh': return `${ep.user ? `${ep.user}@` : ''}${ep.host || '127.0.0.1'}${ep.port ? `:${ep.port}` : ''}`
    case 'wsl': return ep.distro ?? ''
    case 'rdp': return `${ep.host ?? ''}${ep.port ? `:${ep.port}` : ''}`
    case 'vmconnect': return ep.vm ?? ''
    case 'adb': return ep.serial ?? ''
    default: return ''
  }
}

interface Options {
  locale: Locale
  driverID: string
  name: string
  onCopy: (text: string) => void
  onError: (title: string, e: unknown) => void
}

/** Runs the actions of a VM's endpoints, one at a time per endpoint. */
export function endpointActionLabel(locale: Locale, kind: string, action: EndpointAction): string {
  const tr = (k: I18nKey) => t(locale, k)
  switch (action) {
    case 'terminal': return tr('endpointOpenTerminal')
    case 'vscode': return tr('endpointOpenVSCode')
    case 'config': return tr('sshWriteConfig')
    case 'edit': return tr('endpointEditConnection')
    case 'shell': return tr('endpointOpenADBShell')
    case 'copy': return tr('endpointCopyADB')
    case 'open': return tr(kind === 'vmconnect' ? 'endpointOpenVMConnect' : 'endpointOpenRDP')
  }
}

export function endpointKindLabel(locale: Locale, kind: string, fallback?: string): string {
  const tr = (k: I18nKey) => t(locale, k)
  switch (kind) {
    case 'ssh': return tr('endpointKindSSH')
    case 'wsl': return tr('endpointKindWSL')
    case 'rdp': return tr('endpointKindRDP')
    case 'vmconnect': return tr('endpointKindVMConnect')
    case 'adb': return tr('endpointKindADB')
    default: return fallback ?? kind
  }
}

export function useEndpointActions({ locale, driverID, name, onCopy, onError }: Options) {
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  const [endpointBusy, setEndpointBusy] = useState('')
  useEffect(() => { setEndpointBusy('') }, [driverID, name])

  const runEndpointAction = (ep: VMEndpoint, action: EndpointAction | '') => {
    const busyKey = `${endpointKey(ep)}:${action}`
    setEndpointBusy(busyKey)
    const done = () => setEndpointBusy((cur) => (cur === busyKey ? '' : cur))
    if (action === 'copy') {
      api.GetVMEndpointCommand(driverID, name, ep.kind)
        .then((cmd) => onCopy(cmd))
        .catch((e) => onError(tr('failEndpointCommand'), e))
        .finally(done)
      return
    }
    api.OpenVMEndpoint(driverID, name, ep.kind, action)
      .catch((e) => onError(tr('failEndpointOpen'), e))
      .finally(done)
  }
  const actionLabel = (kind: string, action: EndpointAction): string => endpointActionLabel(locale, kind, action)
  const kindLabel = (kind: string): string => endpointKindLabel(locale, kind)

  return { endpointBusy, runEndpointAction, endpointActionLabel: actionLabel, endpointKindLabel: kindLabel }
}

interface SectionProps {
  locale: Locale
  endpoints: VMEndpoint[] | undefined
  /** The endpoint already offered as the page's primary action. */
  promotedEndpoint: VMEndpoint | undefined
  state: ReturnType<typeof useEndpointActions>
}

export const EndpointSection: React.FC<SectionProps> = ({ locale, endpoints, promotedEndpoint, state }) => {
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  const { endpointBusy, runEndpointAction, endpointActionLabel, endpointKindLabel } = state
  // One flat list. The endpoint promoted to the header keeps only its secondary actions here, so the
  // primary action is never offered twice; every other endpoint lists all of its actions.
  const rows = orderEndpoints(endpoints).flatMap((ep) => {
    const promoted = promotedEndpoint === ep || (!!promotedEndpoint && endpointKey(promotedEndpoint) === endpointKey(ep))
    const actions = promoted ? secondaryEndpointActions(ep.kind) : endpointActions(ep.kind)
    return promoted && actions.length === 0 ? [] : [{ ep, actions }]
  })
  if (rows.length === 0) return null
  return (
    <section className="section" aria-labelledby="endpoints-title">
      <h2 className="section-title" id="endpoints-title">{tr('endpointsTitle')}</h2>
      <div className="conn-list">
        {rows.map(({ ep, actions }) => (
          <div className="conn-row" key={endpointKey(ep)}>
            <div className="conn-main">
              <span className="conn-title">{endpointKindLabel(ep.kind)}</span>
              <span className="conn-meta mono" title={endpointDetail(ep)}>{endpointDetail(ep)}</span>
              {!ep.ready && (
                <span className="conn-status">
                  <span className="conn-status-dot" aria-hidden="true" />
                  {tr('endpointNotReady')}
                </span>
              )}
            </div>
            {ep.ready && actions.length > 0 && (
              <div className="conn-ctrl">
                {actions.map((action) => (
                  <Button
                    key={action}
                    icon={action === 'vscode' ? <Code2 size={13} aria-hidden="true" /> : action === 'copy' ? <Copy size={13} aria-hidden="true" /> : action === 'edit' || action === 'config' ? <Pencil size={13} aria-hidden="true" /> : endpointIcon(ep.kind, 13)}
                    busy={endpointBusy === `${endpointKey(ep)}:${action}`}
                    onClick={() => runEndpointAction(ep, action)}
                  >
                    {endpointActionLabel(ep.kind, action)}
                  </Button>
                ))}
              </div>
            )}
          </div>
        ))}
      </div>
    </section>
  )
}
