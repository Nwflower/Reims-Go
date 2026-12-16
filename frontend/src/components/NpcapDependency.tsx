import { useState } from 'react'
import '../i18n/domains/settings.gen'
import { parseAppError, t } from '../i18n'
import type { ParsedAppError } from '../i18n'
import { NetworkErrorNotice } from './NetworkErrorNotice'
import type { Locale, VMNetworkPlan } from '../types'
import { api } from '../wails'
import { Button } from '../ui/controls'
import { SetRow } from '../ui/settings'

export function NpcapDependency({ plan, locale, disabled, onBusy, onInstalled }: {
  plan: VMNetworkPlan | null
  locale: Locale
  disabled: boolean
  onBusy: (busy: boolean) => void
  onInstalled: () => void
}) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<ParsedAppError | null>(null)
  if (!plan) return null
  if (plan.host_os !== 'windows') {
    return (
      <SetRow
        title={locale === 'zh-CN' ? 'Linux 桥接网络' : 'Linux bridged networking'}
        desc={locale === 'zh-CN'
          ? 'Linux 不需要 Npcap。桥接由内核网卡与 QEMU 处理；若使用用户模式网络则无需额外驱动。'
          : 'Npcap is not needed on Linux. Bridging is handled by the kernel NIC and QEMU; user-mode networking needs no extra driver.'}
      />
    )
  }
  const install = async () => {
    setBusy(true)
    onBusy(true)
    setError(null)
    try { await api.InstallNpcap(); onInstalled() }
    catch (err) { setError(parseAppError(err)) }
    finally { setBusy(false); onBusy(false) }
  }
  return <>
    <SetRow
      title="Npcap"
      desc={t(locale, plan.npcap_installed ? 'npcapInstalled' : busy ? 'npcapInstalling' : 'npcapMissing')}
      disabled={disabled || busy || plan.running_vms.length > 0}
      reason={plan.running_vms.length > 0 ? t(locale, 'npcapStopFirst') : undefined}
      control={!plan.npcap_installed && <Button busy={busy} onClick={install}>{t(locale, 'npcapInstall')}</Button>}
    />
    <NetworkErrorNotice error={error} locale={locale} />
  </>
}
