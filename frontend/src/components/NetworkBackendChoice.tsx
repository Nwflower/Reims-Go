import React from 'react'
import '../i18n/domains/settings.gen'
import { t } from '../i18n'
import type { Locale, VMNetworkPlan } from '../types'
import { Segmented, SetRow, SetValue } from '../ui/settings'

export function NetworkBackendChoice({ plan, backend, locale, disabled, fallback, onChange }: {
  plan: VMNetworkPlan | null
  backend: string
  locale: Locale
  disabled: boolean
  fallback: string
  onChange: (backend: string) => void
}) {
  const title = t(locale, 'bridgePlan')
  if (!plan?.native_available) return <SetValue title={title} value={fallback} />
  return <SetRow
    title={title}
    desc={t(locale, 'bridgeBackendHint')}
    disabled={disabled}
    block={<Segmented label={title} value={backend || plan.backend} wide onChange={onChange} options={[
      { value: 'native', label: t(locale, 'bridgeBackendNative') },
      { value: 'packet', label: t(locale, 'bridgeBackendPacket') },
    ]} />}
  />
}
