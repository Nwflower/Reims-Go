import { useEffect, useState } from 'react'
import { RefreshCw } from 'lucide-react'
import '../i18n/domains/settings.gen'
import { parseAppError, t, type ParsedAppError } from '../i18n'
import { useNetworkPlan } from '../lib/useNetworkPlan'
import { STAMBHA_DRIVER_ID } from '../lib/endpoints'
import type { Locale, VMInfo, VMNetworkSettings } from '../types'
import { Button, IconButton } from '../ui/controls'
import { Segmented, SetGroup, SetRow } from '../ui/settings'
import { api } from '../wails'
import { NetworkErrorNotice } from './NetworkErrorNotice'
import { NpcapDependency } from './NpcapDependency'

interface Props {
  name: string
  locale: Locale
  disabled: boolean
  saved?: string
  onDraft?: (uplink: string | null) => void
  onSaved?: () => void
}

/** Ignore stale profiles while switching guests; only IPSW profiles expose a saved uplink. */
export function SavedARMNetwork({ vm, ...props }: Pick<Props, 'name' | 'locale' | 'disabled' | 'onSaved'> & { vm: VMInfo }) {
  const saved = vm.driver_data?.bridge_uplink
  if (vm.driver_id !== STAMBHA_DRIVER_ID || vm.name !== props.name || typeof saved !== 'string') return null
  return <ARMNetwork key={saved} saved={saved} {...props} />
}

/** A null draft blocks creation while a requested bridge has no validated uplink. */
export function ARMNetwork({ name, locale, disabled, saved = '', onDraft, onSaved }: Props) {
  const [mode, setMode] = useState<'nat' | 'bridge'>(saved ? 'bridge' : 'nat')
  const [uplink, setUplink] = useState(saved)
  const [adapters, setAdapters] = useState<VMNetworkSettings['adapters'] | null>(null)
  const [error, setError] = useState<ParsedAppError | null>(null)
  const [refresh, setRefresh] = useState(0)
  const [busy, setBusy] = useState(false)
  const locked = disabled || busy
  const bridging = mode === 'bridge'
  const selected = adapters?.find(adapter => adapter.guid === uplink && adapter.status === 'Up')
  const { plan, planning, planError } = useNetworkPlan(name, mode, uplink, bridging && !!selected && !disabled, refresh)
  const draft = !bridging ? '' : selected && plan?.npcap_installed && !planning && !planError ? selected.guid : null

  useEffect(() => {
    onDraft?.(busy ? null : draft)
  }, [busy, draft, onDraft])

  useEffect(() => {
    if (!bridging) return
    let active = true
    setAdapters(null)
    setError(null)
    api.ListNetworkAdapters().then(list => {
      if (!active) return
      setAdapters(list ?? [])
      const connected = (list ?? []).filter(adapter => adapter.status === 'Up')
      if (connected.length === 1) setUplink(current => current || connected[0].guid)
    }).catch(reason => { if (active) setError(parseAppError(reason)) })
    return () => { active = false }
  }, [bridging, refresh])

  /** Keep failed edits visible for retry; the VM refresh supplies the committed selection. */
  const apply = async () => {
    if (locked || draft === null || !onSaved) return
    setBusy(true)
    setError(null)
    try {
      await api.ApplyARMNetwork(name, draft)
      onSaved()
    } catch (reason) {
      setError(parseAppError(reason))
    } finally {
      setBusy(false)
    }
  }

  if (disabled && onSaved) {
    const adapter = adapters?.find(item => item.guid === saved)
    return <SetGroup>
      <SetRow title={t(locale, 'networkTitle')} desc={t(locale, 'armNetworkLocked')}
        control={<span>{saved ? [t(locale, 'networkBridge'), adapter?.name].filter(Boolean).join(' · ') : t(locale, 'networkNAT')}</span>} />
      <NetworkErrorNotice error={error} locale={locale} />
    </SetGroup>
  }

  return <SetGroup>
    <SetRow title={t(locale, 'networkTitle')} disabled={locked}
      desc={t(locale, onDraft && bridging ? 'armNetworkRestore' : 'bridgeModeDesc')}
      control={<Segmented label={t(locale, 'networkTitle')} value={mode} onChange={next => { setError(null); setMode(next) }} options={[
        { value: 'nat', label: t(locale, 'networkNAT') },
        { value: 'bridge', label: t(locale, 'networkBridge') },
      ]} />} />
    {bridging && <>
      <SetRow title={t(locale, 'bridgeUplink')} disabled={locked}
        control={<IconButton label={t(locale, 'refresh')} icon={<RefreshCw size={14} />} disabled={locked} onClick={() => setRefresh(value => value + 1)} />}
        block={<div className="bridge-adapters" role="radiogroup" aria-label={t(locale, 'bridgeUplink')}>
          {adapters === null && !error && <span className="muted">{t(locale, 'bridgeLoading')}</span>}
          {adapters?.length === 0 && <span className="muted">{t(locale, 'bridgeNoAdapters')}</span>}
          {adapters && uplink && !adapters.some(adapter => adapter.guid === uplink) && <span className="warn-text">{t(locale, 'bridgeDisconnected')}</span>}
          {adapters?.map(adapter => <label className="bridge-adapter" key={adapter.guid}>
            <input type="radio" name={`arm-uplink-${name}`} checked={adapter.guid === uplink} disabled={locked || adapter.status !== 'Up'}
              onChange={() => { setUplink(adapter.guid); setError(null) }} />
            <span><strong>{adapter.name}</strong><span className="srow-desc">{adapter.description}</span>
              <span className="srow-desc">{adapter.status === 'Up' ? `${t(locale, 'bridgeConnected')} · ${adapter.speed}` : t(locale, 'bridgeDisconnected')}</span></span>
          </label>)}
        </div>} />
      {planning && <div role="status" className="srow-desc">{t(locale, 'bridgePlanPending')}</div>}
      {plan && !plan.npcap_installed && <NpcapDependency plan={plan} locale={locale} disabled={locked} onBusy={setBusy} onInstalled={() => setRefresh(value => value + 1)} />}
      <NetworkErrorNotice error={planError} locale={locale} />
    </>}
    <NetworkErrorNotice error={error} locale={locale} />
    {onSaved && !disabled && draft !== saved && <SetRow title={t(locale, 'bridgeApplyTitle')}
      control={<Button busy={busy} disabled={locked || draft === null} onClick={apply}>{t(locale, 'bridgeApply')}</Button>} />}
  </SetGroup>
}
