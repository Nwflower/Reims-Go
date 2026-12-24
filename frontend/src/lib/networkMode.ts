import type { NetworkProviderInfo, VMNetworkMode, VMNetworkSettings } from '../types'

/** A mode the manager switches, or fallback for a topology it does not manage. */
export function managedNetworkMode(mode: string | undefined, fallback: VMNetworkMode): VMNetworkMode {
  return mode === 'off' || mode === 'nat' || mode === 'bridge' || mode === 'provider' ? mode : fallback
}

/** The uplink ApplyVMNetwork takes: a bridge's adapter or a provider's plugin uplink. */
export function networkUplink(mode: VMNetworkMode, adapter: string, provider: string): string {
  if (mode === 'bridge') return adapter
  if (mode === 'provider') return provider
  return ''
}

/** Plugin networks appear only when a plugin provides one or the VM already uses one. */
export function offersProviderMode(state: Pick<VMNetworkSettings, 'mode' | 'providers'> | null | undefined): boolean {
  return !!state && (state.mode === 'provider' || (state.providers?.length ?? 0) > 0)
}

/** The provider a VM uses, or the first one it could switch to. */
export function defaultProvider(state: Pick<VMNetworkSettings, 'provider' | 'providers'> | null | undefined): string {
  return state?.provider || state?.providers?.[0]?.ref || ''
}

type ProviderOption = { value: string; label: string; detail?: string; disabled?: boolean }

/** Options for a provider picker. A VM's provider whose plugin is gone stays listed, disabled. */
export function providerOptions(providers: NetworkProviderInfo[] | undefined, current = '', currentTitle = ''): ProviderOption[] {
  const options: ProviderOption[] = (providers ?? []).map((p) => ({ value: p.ref, label: p.title || p.ref, detail: p.description || undefined }))
  if (current && !options.some((o) => o.value === current)) {
    options.unshift({ value: current, label: currentTitle || current, disabled: true })
  }
  return options
}
