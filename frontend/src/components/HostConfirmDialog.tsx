import React, { useRef, useState } from 'react'
import { t } from '../i18n'
import { Locale } from '../types'
import { PopupSelect } from '../ui/settings'
import type { ConfirmPrompt } from '../wails'
import { HostDecisionDialog } from './HostDecisionDialog'

type DurationChoice = '10' | '30' | '60' | 'until_phase_exit'

interface Props {
  locale: Locale
  request: ConfirmPrompt
  onResolve: (approved: boolean, durationMinutes: number, untilPhaseExit: boolean) => void
}

export const HostConfirmDialog: React.FC<Props> = ({ locale, request, onResolve }) => {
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

  const allowLabel = request.confirm_label || t(locale, 'confirmAllow')
  const denyLabel = request.cancel_label || t(locale, 'confirmDeny')

  return (
    <HostDecisionDialog
      locale={locale}
      tone={request.danger ? 'warn' : 'info'}
      title={request.title}
      description={request.message}
      pluginName={request.plugin_name || request.plugin_id}
      publisher={request.publisher}
      trust={request.trust}
      cancelLabel={denyLabel}
      confirmLabel={allowLabel}
      confirmVariant={request.danger ? 'danger' : 'primary'}
      onDecision={resolveOnce}
    >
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
    </HostDecisionDialog>
  )
}
