import React from 'react'
import '../i18n/domains/settings.gen'
import { t } from '../i18n'
import { formatNameList } from '../lib/format'
import type { Locale, VMNetworkPlan } from '../types'

export function NetworkMigrationNotice({ plan, locale }: { plan: VMNetworkPlan | null; locale: Locale }) {
  if (!plan?.migration_required) return null
  return <div className="notice notice-warn" role="status">
    <div>{t(locale, plan.backend === 'native' ? 'bridgeMigrationNativeHint' : 'bridgeMigrationHint', { names: formatNameList(locale, plan.migration_vms) })}</div>
    <div>{plan.running_vms.length > 0
      ? t(locale, 'bridgeMigrationStop', { names: formatNameList(locale, plan.running_vms) })
      : t(locale, 'bridgeMigrationReady')}</div>
  </div>
}
