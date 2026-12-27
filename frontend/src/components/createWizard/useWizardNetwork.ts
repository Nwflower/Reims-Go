import { useEffect, useState } from 'react'
import { type ParsedAppError, parseAppError } from '../../i18n'
import { useNetworkPlan } from '../../lib/useNetworkPlan'
import type { Locale, NetworkProviderInfo, VMNetworkSettings } from '../../types'
import { api } from '../../wails'
import type { WizardForm } from './useWizardForm'

export function useWizardNetwork(form: WizardForm, reviewing: boolean, locale: Locale) {
  const { opts, setOpts } = form
  const [dependencyBusy, setDependencyBusy] = useState(false)
  const [dependencyRefresh, setDependencyRefresh] = useState(0)
  const networkMode = opts.network_mode ?? (opts.network ? 'nat' : 'off')
  const [networkAdapters, setNetworkAdapters] = useState<VMNetworkSettings['adapters'] | null>(null)
  const [networkError, setNetworkError] = useState<ParsedAppError | null>(null)
  const bridging = reviewing && networkMode === 'bridge'
  const { plan: networkPlan, planning: networkPlanning, planError: networkPlanError } = useNetworkPlan(
    opts.name.trim(),
    networkMode,
    opts.uplink_guid ?? '',
    bridging,
    `${dependencyRefresh}:${locale}`,
  )
  const networkBlocked = (networkMode === 'bridge' && (networkPlanning || !!networkPlanError || !networkPlan || !opts.uplink_guid)) ||
    (networkMode === 'provider' && !opts.network_provider)
  const [networkProviders, setNetworkProviders] = useState<NetworkProviderInfo[]>([])

  useEffect(() => {
    if (!reviewing) return
    let active = true
    api.ListNetworkProviders()
      .then((list) => { if (active) setNetworkProviders(list ?? []) })
      .catch((error) => console.warn('[create] list network plugins failed:', error))
    return () => { active = false }
  }, [reviewing, locale])

  useEffect(() => {
    if (!bridging) return
    let active = true
    setNetworkError(null)
    api.ListNetworkAdapters()
      .then((list) => {
        if (!active) return
        setNetworkAdapters(list ?? [])
        const connected = (list ?? []).filter((adapter) => adapter.status === 'Up')
        if (connected.length === 1) {
          setOpts((current) => (current.uplink_guid ? current : { ...current, uplink_guid: connected[0].guid }))
        }
      })
      .catch((error) => { if (active) setNetworkError(parseAppError(error)) })
    return () => { active = false }
  }, [bridging, locale, setOpts])

  return {
    networkBlocked, dependencyBusy,
    summary: {
      networkMode, networkAdapters, networkProviders, networkError, networkPlan, networkPlanning, networkPlanError,
      onDependencyBusy: setDependencyBusy,
      onDependencyInstalled: () => setDependencyRefresh((value) => value + 1),
    },
  }
}
