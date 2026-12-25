import * as Alert from '@radix-ui/react-alert-dialog'
import React, { useRef } from 'react'
import { t } from '../i18n'
import { Locale } from '../types'
import { Button } from '../ui/controls'

interface Props {
  locale: Locale
  tone: 'warn' | 'info'
  title: string
  subtitle?: string
  description: string
  pluginName: string
  publisher?: string
  trust?: string
  cancelLabel: string
  confirmLabel: string
  confirmVariant?: 'primary' | 'danger'
  onDecision: (approved: boolean) => void
  children?: React.ReactNode
}

export const HostDecisionDialog: React.FC<Props> = ({
  locale,
  tone,
  title,
  subtitle,
  description,
  pluginName,
  publisher,
  trust,
  cancelLabel,
  confirmLabel,
  confirmVariant = 'primary',
  onDecision,
  children,
}) => {
  const cancelRef = useRef<HTMLButtonElement | null>(null)
  const prevFocusRef = useRef<HTMLElement | null>(
    typeof document !== 'undefined' && document.activeElement instanceof HTMLElement
      ? document.activeElement
      : null,
  )
  const sourceDetail = [publisher, trust].filter(Boolean).join(' · ')

  return (
    <Alert.Root open onOpenChange={(open) => { if (!open) onDecision(false) }}>
      <Alert.Portal>
        <Alert.Overlay className="overlay" />
        <Alert.Content
          className="dialog rg-p-dialog sm"
          data-tone={tone}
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
            <Alert.Title className="dialog-title">{title}</Alert.Title>
            <div className="stack-2" style={{ marginTop: 'var(--sp-2)', fontSize: 'var(--fs-13)' }}>
              {subtitle && <div style={{ fontWeight: 600, color: 'var(--text-1)' }}>{subtitle}</div>}
              <div className="muted">
                {t(locale, 'elevateSource', { name: pluginName })}
                {sourceDetail ? ` (${sourceDetail})` : ''}
              </div>
              <Alert.Description className="dialog-desc" style={{ marginTop: 0 }}>{description}</Alert.Description>
              {children}
            </div>
          </div>
          <div className="dialog-foot">
            <Alert.Cancel asChild>
              <Button ref={cancelRef} autoFocus onClick={() => onDecision(false)}>{cancelLabel}</Button>
            </Alert.Cancel>
            <Alert.Action asChild>
              <Button variant={confirmVariant} onClick={() => onDecision(true)}>{confirmLabel}</Button>
            </Alert.Action>
          </div>
        </Alert.Content>
      </Alert.Portal>
    </Alert.Root>
  )
}
