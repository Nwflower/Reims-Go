import * as Alert from '@radix-ui/react-alert-dialog'
import React from 'react'
import { t } from '../i18n'
import { Locale } from '../types'

interface Props {
  locale: Locale
  name: string
  onCancel: () => void
  onConfirm: () => void
}

export const OnlineRecoveryDialog: React.FC<Props> = ({ locale, name, onCancel, onConfirm }) => (
  <Alert.Root open onOpenChange={(open) => { if (!open) onCancel() }}>
    <Alert.Portal>
      <Alert.Overlay className="overlay" />
      <Alert.Content className="dialog rg-p-dialog sm" data-tone="neutral">
        <div className="dialog-body">
          <Alert.Title className="dialog-title">{t(locale, 'onlineRecoveryTitle')}</Alert.Title>
          <Alert.Description className="dialog-desc">
            {t(locale, 'onlineRecoveryDesc', { name })}
          </Alert.Description>
        </div>
        <div className="dialog-foot">
          <Alert.Cancel asChild>
            <button type="button" className="btn rg-p-button">{t(locale, 'cancel')}</button>
          </Alert.Cancel>
          <Alert.Action asChild>
            <button type="button" className="btn rg-p-button btn-primary" onClick={onConfirm}>
              {t(locale, 'onlineRecoveryConfirm')}
            </button>
          </Alert.Action>
        </div>
      </Alert.Content>
    </Alert.Portal>
  </Alert.Root>
)
