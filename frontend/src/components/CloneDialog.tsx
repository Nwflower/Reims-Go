import React, { useState } from 'react'
import { t } from '../i18n'
import { Locale } from '../types'
import { ConfirmDialog } from '../ui/dialog'

interface Props {
  locale: Locale
  sourceName: string
  defaultCloneName: string
  onCancel: () => void
  onConfirm: (cloneName: string) => void
}

export const CloneDialog: React.FC<Props> = ({ locale, sourceName, defaultCloneName, onCancel, onConfirm }) => {
  const [cloneName, setCloneName] = useState(defaultCloneName)
  const trimmed = cloneName.trim()
  return (
    <ConfirmDialog
      tone="neutral"
      title={t(locale, 'cloneTitle', { name: sourceName })}
      description={t(locale, 'cloneDesc')}
      cancelLabel={t(locale, 'cancel')}
      confirmLabel={t(locale, 'cloneConfirm')}
      confirmDisabled={!trimmed}
      onCancel={onCancel}
      onConfirm={() => { if (trimmed) onConfirm(trimmed) }}
    >
      <div className="field field-spaced">
        <label className="field-label" htmlFor="clone-name">{t(locale, 'cloneNameLabel')}</label>
        <input
          id="clone-name"
          className="input rg-p-input mono"
          value={cloneName}
          spellCheck={false}
          autoComplete="off"
          onChange={(e) => setCloneName(e.target.value)}
          onKeyDown={(e) => { if (e.key === 'Enter' && trimmed) onConfirm(trimmed) }}
          autoFocus
        />
      </div>
    </ConfirmDialog>
  )
}
