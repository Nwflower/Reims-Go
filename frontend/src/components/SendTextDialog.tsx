import React, { useState } from 'react'
import { t } from '../i18n'
import { shortcut, isShortcut } from '../lib/shortcuts'
import { Locale } from '../types'
import { ConfirmDialog } from '../ui/dialog'

interface Props {
  locale: Locale
  vmName: string
  guestToolsConnected: boolean
  onCancel: () => void
  onConfirm: (text: string) => void
}

export const SendTextDialog: React.FC<Props> = ({ locale, vmName, guestToolsConnected, onCancel, onConfirm }) => {
  const [text, setText] = useState('')
  const canSend = text.length > 0

  return (
    <ConfirmDialog
      tone="neutral"
      title={t(locale, 'sendTextTitle', { name: vmName })}
      description={t(locale, guestToolsConnected ? 'sendTextDesc' : 'sendTextDescNoGT', { shortcut: shortcut('Enter') })}
      cancelLabel={t(locale, 'cancel')}
      confirmLabel={t(locale, 'sendTextConfirm', { shortcut: shortcut('Enter') })}
      confirmDisabled={!canSend}
      onCancel={onCancel}
      onConfirm={() => { if (canSend) onConfirm(text) }}
    >
      <div className="field field-spaced">
        <textarea
          className="input rg-p-input textarea"
          rows={4}
          placeholder={t(locale, 'sendTextPlaceholder')}
          value={text}
          onChange={(e) => setText(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === 'Enter' && isShortcut(e.nativeEvent) && canSend) {
              e.preventDefault()
              onConfirm(text)
            }
          }}
          autoFocus
        />
      </div>
    </ConfirmDialog>
  )
}
