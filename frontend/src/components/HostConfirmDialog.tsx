import * as Alert from '@radix-ui/react-alert-dialog'
import React, { useRef, useState } from 'react'
import { t } from '../i18n'
import { Locale } from '../types'
import { Button } from '../ui/controls'
import { PopupSelect } from '../ui/settings'
import type { ConfirmPrompt } from '../wails'

type DurationChoice = '10' | '30' | '60' | 'until_phase_exit'

interface Props {
  locale: Locale
  request: ConfirmPrompt
  onResolve: (approved: boolean, durationMinutes: number, untilPhaseExit: boolean) => void
}

export const HostConfirmDialog: React.FC<Props> = ({ locale, request, onResolve }) => {
  const cancelRef = useRef<HTMLButtonElement | null>(null)
  const resolvedRef = useRef(false)
  const initialChoice: DurationChoice = request.prefer_until_phase_exit
    ? 'until_phase_exit'
    : request.default_duration_minutes === 10
      ? '10'
      : request.default_duration_minutes === 60
        ? '60'
        : '30'
  const [duration, setDuration] = useState<DurationChoice>(initialChoice)

  const resolveOnce = (approved: boolean) => {
    if (resolvedRef.current) return
    resolvedRef.current = true
    const untilExit = duration === 'until_phase_exit'
    const mins = untilExit ? 0 : Number(duration) || 30
    onResolve(approved, mins, untilExit)
  }

  const prevFocusRef = useRef<HTMLElement | null>(
    typeof document !== 'undefined' && document.activeElement instanceof HTMLElement
      ? document.activeElement
      : null,
  )

  const sourceDetail = [request.publisher, request.trust].filter(Boolean).join(' · ')
  // Host-owned prompts have no requesting plugin, so they omit the source line.
  const hostOwned = request.kind === 'host_github_mirror'
  const allowLabel = request.confirm_label || t(locale, 'confirmAllow')
  const denyLabel = request.cancel_label || t(locale, 'confirmDeny')

  return (
    <Alert.Root open onOpenChange={(open) => { if (!open) resolveOnce(false) }}>
      <Alert.Portal>
        <Alert.Overlay className="overlay" />
        <Alert.Content
          className="dialog rg-p-dialog sm"
          data-tone={request.danger ? 'warn' : 'info'}
          onOpenAutoFocus={(e) => {
            e.preventDefault()
            cancelRef.current?.focus({ preventScroll: true })
          }}
          onCloseAutoFocus={(e) => {
            e.preventDefault()
            const prev = prevFocusRef.current
            if (prev?.isConnected) prev.focus({ preventScroll: true })
          }}
        >
          <div className="dialog-body">
            <Alert.Title className="dialog-title">{request.title}</Alert.Title>
            <div className="stack-2" style={{ marginTop: 'var(--sp-2)', fontSize: 'var(--fs-13)' }}>
              {!hostOwned && (
                <div className="muted">
                  {t(locale, 'elevateSource', { name: request.plugin_name || request.plugin_id })}
                  {sourceDetail ? ` (${sourceDetail})` : ''}
                </div>
              )}
              <Alert.Description className="dialog-desc" style={{ marginTop: 0 }}>{request.message}</Alert.Description>
              {request.kind === 'protected_phase' && (
                <div className="muted">{t(locale, 'confirmPhaseScope')}</div>
              )}
              {request.allow_duration_choice && (
                <div className="hstack" style={{ justifyContent: 'space-between', marginTop: 'var(--sp-2)' }}>
                  <span>{t(locale, 'confirmDurationLabel')}</span>
                  <PopupSelect<DurationChoice>
                    label={t(locale, 'confirmDurationLabel')}
                    value={duration}
                    onChange={setDuration}
                    options={[
                      { value: '10', label: t(locale, 'confirmDuration10') },
                      { value: '30', label: t(locale, 'confirmDuration30') },
                      { value: '60', label: t(locale, 'confirmDuration60') },
                      { value: 'until_phase_exit', label: t(locale, 'confirmDurationUntilExit') },
                    ]}
                  />
                </div>
              )}
            </div>
          </div>
          <div className="dialog-foot">
            <Alert.Cancel asChild>
              <Button ref={cancelRef} autoFocus onClick={() => resolveOnce(false)}>{denyLabel}</Button>
            </Alert.Cancel>
            <Alert.Action asChild>
              <Button variant={request.danger ? 'danger' : 'primary'} onClick={() => resolveOnce(true)}>{allowLabel}</Button>
            </Alert.Action>
          </div>
        </Alert.Content>
      </Alert.Portal>
    </Alert.Root>
  )
}
