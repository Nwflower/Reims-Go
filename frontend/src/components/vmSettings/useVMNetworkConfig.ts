import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { parseAppError, type ParsedAppError } from '../../i18n'
import { defaultProvider, managedNetworkMode, networkUplink as applyUplink } from '../../lib/networkMode'
import { useNetworkPlan } from '../../lib/useNetworkPlan'
import type { Locale, VMDetail, VMNetworkSettings } from '../../types'
import { api } from '../../wails'
import { networkControls, networkUplink, type NetworkMode as Mode } from './vmNetworkHelpers'

interface Options {
  name: string
  locale: Locale
  running: boolean
  disabled: boolean
  editor: 'advanced' | 'inspector'
  detail?: VMDetail | null
  onBusy?: (busy: boolean) => void
  onSaved: () => void
}

// Both callers key the editor by VM. Only the inspector preselects a bridge
// adapter; both preserve uncommitted choices across the inspector's background refreshes.
export function useVMNetworkConfig({ name, locale, running, disabled, editor, detail, onBusy, onSaved }: Options) {
  const available = !!name && (editor === 'advanced' || !!detail)
  const quick = editor === 'inspector'
  const [state, setState] = useState<VMNetworkSettings | null>(null)
  const [modeEdit, setModeEdit] = useState<Mode>()
  const [uplinkEdit, setUplinkEdit] = useState<string>()
  const [providerEdit, setProviderEdit] = useState<string>()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<ParsedAppError | null>(null)
  const [refreshKey, setRefreshKey] = useState(0)
  const refreshPlan = () => setRefreshKey((v) => v + 1)
  const request = useRef(0)
  const applying = useRef(false)
  useLayoutEffect(() => () => { ++request.current }, [name])

  function update(next: VMNetworkSettings, preserveEdits: boolean) {
    setState(next)
    refreshPlan()
    setModeEdit((cur) => preserveEdits && cur !== next.mode ? cur : undefined)
    const nextUplink = networkUplink(next, quick)
    setUplinkEdit((cur) => preserveEdits && cur !== nextUplink ? cur : undefined)
    setProviderEdit((cur) => preserveEdits && cur !== defaultProvider(next) ? cur : undefined)
  }

  useEffect(() => {
    if (!available || applying.current) return
    const seq = ++request.current
    if (!quick) {
      setState(null)
      setError(null)
    }
    api.GetVMNetworkSettings(name).then((next) => {
      if (seq === request.current && next) update(next, quick)
    }).catch((e) => {
      if (seq === request.current) setError(parseAppError(e))
    })
    return () => { if (seq === request.current) ++request.current }
  }, [name, available, running, locale, quick, detail?.network, detail?.network_mode])

  const baseMode: Mode = state ? managedNetworkMode(state.mode, 'nat')
    : detail?.network_mode === 'bridge' || detail?.network_mode === 'provider' ? detail.network_mode : detail && !detail.network ? 'off' : 'nat'
  const baseUplink = networkUplink(state, quick)
  const mode = modeEdit ?? baseMode
  const uplink = uplinkEdit ?? baseUplink
  const baseProvider = defaultProvider(state)
  const provider = providerEdit ?? baseProvider
  const custom = state?.mode === 'custom' || detail?.network_mode === 'custom'
  const { plan, planning, planError } = useNetworkPlan(
    name, mode, applyUplink(mode, uplink, provider), available && !!state && !custom && (!quick || mode === 'bridge' || mode === 'provider'), `${refreshKey}:${locale}`,
  )
  const controls = networkControls({
    state, mode, uplink, provider, running, disabled: !available || disabled || busy, custom, quick,
    planBlocked: planning || !!planError,
  })

  function changeMode(next: Mode) {
    if (controls.modeDisabled) return
    setModeEdit(next === baseMode ? undefined : next)
    setError(null)
  }

  function changeUplink(next: string) {
    if (controls.uplinkDisabled) return
    setUplinkEdit(next === baseUplink ? undefined : next)
    setError(null)
  }

  function changeProvider(next: string) {
    if (controls.uplinkDisabled) return
    setProviderEdit(next === baseProvider ? undefined : next)
    setError(null)
  }

  function cancel() {
    setModeEdit(undefined)
    setUplinkEdit(undefined)
    setProviderEdit(undefined)
    setError(null)
  }

  function changeBusy(value: boolean) {
    setBusy(value)
    onBusy?.(value)
  }

  async function apply() {
    if (!controls.canApply || applying.current) return
    const seq = ++request.current
    applying.current = true
    changeBusy(true)
    setError(null)
    try {
      const next = await api.ApplyVMNetwork(name, mode, applyUplink(mode, uplink, provider))
      if (seq !== request.current) return
      update(next, false)
      onSaved()
    } catch (e) {
      if (seq !== request.current) return
      setError(parseAppError(e))
      // An incomplete rollback can leave a repairable bridge on the host.
      try {
        const actual = await api.GetVMNetworkSettings(name)
        if (seq === request.current) update(actual, false)
      } catch (refreshError) {
        console.warn('[network] refresh settings after apply failure:', refreshError)
      }
    } finally {
      applying.current = false
      // A category change unmounts the pane while the parent modal still owns its busy flag.
      changeBusy(false)
    }
  }

  return {
    ...controls, state, mode, uplink, provider, busy, error, custom, plan, planning, planError,
    changeMode, changeUplink, changeProvider, changeBusy, refreshPlan, apply, cancel,
  }
}
