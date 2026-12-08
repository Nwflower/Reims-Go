import * as Alert from '@radix-ui/react-alert-dialog'
import * as RDialog from '@radix-ui/react-dialog'
import { X } from 'lucide-react'
import React from 'react'
import { Button, IconButton } from './controls'

interface ConfirmDialogProps {
  title: string
  description: string
  cancelLabel: string
  confirmLabel: string
  onCancel: () => void
  /** Call preventDefault to keep the dialog open. */
  onConfirm: (e: React.MouseEvent<HTMLButtonElement>) => void
  tone?: 'neutral' | 'danger'
  children?: React.ReactNode
}

export const ConfirmDialog: React.FC<ConfirmDialogProps> = ({ title, description, cancelLabel, confirmLabel, onCancel, onConfirm, tone = 'danger', children }) => {
  const prevFocusRef = React.useRef<HTMLElement | null>(
    typeof document !== 'undefined' && document.activeElement instanceof HTMLElement
      ? document.activeElement
      : null,
  )
  return (
    <Alert.Root open onOpenChange={(open) => { if (!open) onCancel() }}>
      <Alert.Portal>
        <Alert.Overlay className="overlay overlay-confirm" />
        <Alert.Content
          className="dialog rg-p-dialog sm dialog-confirm"
          data-tone={tone}
          onCloseAutoFocus={(e) => {
            e.preventDefault()
            const prev = prevFocusRef.current
            if (prev?.isConnected) prev.focus({ preventScroll: true })
          }}
        >
          <div className="dialog-body">
            <Alert.Title className="dialog-title">{title}</Alert.Title>
            <Alert.Description className="dialog-desc">{description}</Alert.Description>
            {children}
          </div>
          <div className="dialog-foot">
            <Alert.Cancel asChild><Button>{cancelLabel}</Button></Alert.Cancel>
            <Alert.Action asChild onClick={onConfirm}><Button variant={tone === 'danger' ? 'danger' : 'primary'}>{confirmLabel}</Button></Alert.Action>
          </div>
        </Alert.Content>
      </Alert.Portal>
    </Alert.Root>
  )
}

interface Props {
  title: string
  subtitle?: string
  closeLabel: string
  /** While false, Esc / ✕ are ignored (e.g. during a create). */
  dismissable?: boolean
  onClose: () => void
  /** Extra class on the dialog box, e.g. a wider variant. */
  className?: string
  /** Exposed as data-tone for themes (ui-contract). */
  tone?: 'neutral' | 'danger' | 'warn'
  children: React.ReactNode
}

/** Modal frame: head with title and ✕; children supply body/steps/foot sections. */
export const Modal: React.FC<Props> = ({ title, subtitle, closeLabel, dismissable = true, onClose, className, tone = 'neutral', children }) => {
  const prevFocusRef = React.useRef<HTMLElement | null>(
    typeof document !== 'undefined' && document.activeElement instanceof HTMLElement
      ? document.activeElement
      : null,
  )
  return (
    <RDialog.Root open onOpenChange={(open) => { if (!open && dismissable) onClose() }}>
      <RDialog.Portal>
        <RDialog.Overlay className="overlay" />
        <RDialog.Content
          className={className ? `dialog rg-p-dialog ${className}` : 'dialog rg-p-dialog'}
          data-tone={tone}
          onInteractOutside={(e) => e.preventDefault()}
          // Focus the first enabled form field, or the dialog container itself when there is
          // none, so the top-right ✕ close button's tooltip never pops on open.
          onOpenAutoFocus={(e) => {
            const root = e.currentTarget as HTMLElement | null
            if (!root) return
            e.preventDefault()
            const first = root.querySelector<HTMLElement>(
              'input:not(:disabled):not([type="hidden"]):not([type="radio"]:not(:checked)), select:not(:disabled), textarea:not(:disabled)',
            )
            if (first) {
              first.focus({ preventScroll: true })
            }
            if (!root.contains(document.activeElement)) {
              root.focus({ preventScroll: true })
            }
          }}
          onCloseAutoFocus={(e) => {
            e.preventDefault()
            const prev = prevFocusRef.current
            if (prev?.isConnected) prev.focus({ preventScroll: true })
          }}
        >
          <div className="dialog-head">
            <div>
              <RDialog.Title className="dialog-title">{title}</RDialog.Title>
              {subtitle ? <RDialog.Description className="dialog-desc">{subtitle}</RDialog.Description> : <RDialog.Description />}
            </div>
            <RDialog.Close asChild>
              <IconButton label={closeLabel} icon={<X size={16} />} disabled={!dismissable} />
            </RDialog.Close>
          </div>
          {children}
        </RDialog.Content>
      </RDialog.Portal>
    </RDialog.Root>
  )
}
