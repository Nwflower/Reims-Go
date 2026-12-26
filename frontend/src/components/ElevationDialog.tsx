import React, { useRef } from 'react'
import { t } from '../i18n'
import { Locale } from '../types'
import type { ElevationPrompt } from '../wails'
import { HostDecisionDialog } from './HostDecisionDialog'

interface Props {
  locale: Locale
  request: ElevationPrompt
  onResolve: (approved: boolean) => void
}

function actionText(locale: Locale, action: string): { title: string; description: string } {
  switch (action) {
    case 'hyperv.enable':
      return {
        title: t(locale, 'elevateActionHyperVEnableTitle'),
        description: t(locale, 'elevateActionHyperVEnableDesc'),
      }
    case 'hyperv.addAdminGroup':
      return {
        title: t(locale, 'elevateActionHyperVAdminTitle'),
        description: t(locale, 'elevateActionHyperVAdminDesc'),
      }
    case 'sandbox.enable':
      return {
        title: t(locale, 'elevateActionSandboxEnableTitle'),
        description: t(locale, 'elevateActionSandboxEnableDesc'),
      }
    default:
      return {
        title: t(locale, 'elevateActionFallbackTitle', { action }),
        description: t(locale, 'elevateActionFallbackDesc'),
      }
  }
}

export const ElevationDialog: React.FC<Props> = ({ locale, request, onResolve }) => {
  const resolvedRef = useRef(false)
  const resolveOnce = (approved: boolean) => {
    if (resolvedRef.current) return
    resolvedRef.current = true
    onResolve(approved)
  }
  const { title: actionTitle, description } = actionText(locale, request.action)
  return (
    <HostDecisionDialog
      locale={locale}
      tone="warn"
      title={t(locale, 'elevateTitle')}
      subtitle={actionTitle}
      description={description}
      pluginName={request.plugin_name || request.plugin_id}
      publisher={request.publisher}
      trust={request.trust}
      cancelLabel={t(locale, 'cancel')}
      confirmLabel={t(locale, 'elevateConfirm')}
      onDecision={resolveOnce}
    />
  )
}
