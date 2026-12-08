import { ExternalLink } from 'lucide-react'
import React, { useState } from 'react'
import { I18nKey, parseAppError, t } from '../i18n'
import { Locale } from '../types'
import { Button } from '../ui/controls'
import { ConfirmDialog } from '../ui/dialog'
import { api } from '../wails'

const APPLE_SLA_URL = 'https://www.apple.com/legal/sla'

interface Props {
  locale: Locale
  confirmLabel: string
  onCancel: () => void
  onConfirm: () => void
  onError?: (title: string, err: unknown) => void
}

export const AppleSLAConfirmDialog: React.FC<Props> = ({
  locale,
  confirmLabel,
  onCancel,
  onConfirm,
  onError,
}) => {
  const tr = (k: I18nKey, vars?: Record<string, string | number>) => t(locale, k, vars)
  const [openErr, setOpenErr] = useState('')

  const openSLA = () => {
    setOpenErr('')
    api.OpenURL(APPLE_SLA_URL).catch((err) => {
      if (onError) onError(tr('failGeneric'), err)
      setOpenErr(parseAppError(err).summary)
    })
  }

  return (
    <ConfirmDialog
      title={tr('appleSLADialogTitle')}
      description={tr('appleSLADialogDesc')}
      cancelLabel={tr('cancel')}
      confirmLabel={confirmLabel}
      tone="neutral"
      onCancel={onCancel}
      onConfirm={onConfirm}
    >
      <div className="sla-dialog-actions">
        <Button icon={<ExternalLink size={13} aria-hidden="true" />} onClick={openSLA}>
          {tr('appleSLAViewButton')}
        </Button>
        {openErr && (
          <div className="notice notice-error" role="alert">
            {openErr}
          </div>
        )}
      </div>
    </ConfirmDialog>
  )
}
