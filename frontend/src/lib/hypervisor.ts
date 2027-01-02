import '../i18n/domains/settings.gen'
import { I18nKey, t } from '../i18n'
import { vmRefKey } from './vmRef'
import { hostCapabilities, type HostCapabilities } from './hostCapabilities'
import type { Config, HostReport, Locale, Task, VMListItem } from '../types'

interface HypervisorSettingsView {
  supported: boolean
  gateEnabled: boolean
  expanded: boolean
  badgeClass: 'badge-ok' | 'badge-warn' | 'badge-accent'
  badgeLabel: string
  subLabel: string
  stateLine: string
  actionLabel: string
  actionVariant: 'primary' | 'secondary'
  targetEnable: boolean
  isUndo: boolean
  disableBlockedByVMs: boolean
  showHVCINotice: boolean
}

interface HostWHPXSummary {
  short: string
  hint: string
  tone: 'ok' | 'warn'
  canEnable: boolean
}

const BLOCKING_VM_STATES = new Set(['running', 'starting', 'stopping', 'suspending', 'resuming'])

export function hasHypervisorBlockingWork(
  vms: VMListItem[] | null | undefined,
  transitions: Record<string, string> | undefined,
  tasks?: Task[],
): boolean {
  for (const vm of vms ?? []) {
    const st = transitions?.[vmRefKey(vm)] ?? transitions?.[vm.name] ?? vm.state
    if (BLOCKING_VM_STATES.has(st)) return true
  }
  if (transitions) {
    for (const tr of Object.values(transitions)) {
      if (tr && BLOCKING_VM_STATES.has(tr)) return true
    }
  }
  for (const task of tasks ?? []) {
    if (task.status === 'running' && task.kind === 'vm-create') return true
  }
  return false
}

export function buildHypervisorSettingsView(
  locale: Locale,
  host: Pick<HostReport, 'whpx' | 'pending_hypervisor_boot' | 'hypervisor_boot_launch' | 'hvci_enabled' | 'vbs_running'>
    & Partial<Pick<HostReport, 'capabilities' | 'os' | 'arch'>>,
  config: Pick<Config, 'enable_hypervisor_switch'>,
  hasBlockingWork: boolean,
): HypervisorSettingsView {
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  const supported = Boolean(host.whpx) && host.whpx !== 'unsupported'
    && (host.capabilities?.hypervisor_boot ?? true)
  const gateEnabled = supported && Boolean(config.enable_hypervisor_switch)
  const pending = host.pending_hypervisor_boot === 'auto' || host.pending_hypervisor_boot === 'off'
    ? host.pending_hypervisor_boot
    : ''
  // The last setting this app wrote may differ from the live WHPX probe.
  const bootLaunch = host.hypervisor_boot_launch === 'auto' || host.hypervisor_boot_launch === 'off'
    ? host.hypervisor_boot_launch
    : ''
  const running = host.whpx === 'ready'
  // Keep a way to undo "off" even if VBS kept the hypervisor running.
  const isUndo = pending !== ''
  const effectiveOn = isUndo ? pending === 'auto' : running && bootLaunch !== 'off'
  const targetEnable = !effectiveOn

  let badgeClass: HypervisorSettingsView['badgeClass'] = 'badge-warn'
  let badgeKey: I18nKey = 'whpxNoHvShort'
  let subKey: I18nKey = 'hypervisorSubNoHv'

  if (pending === 'off') {
    badgeClass = 'badge-warn'
    badgeKey = 'hypervisorBadgePendingOff'
    subKey = 'hypervisorSubPendingOff'
  } else if (pending === 'auto') {
    badgeClass = 'badge-accent'
    badgeKey = 'hypervisorBadgePendingOn'
    subKey = 'hypervisorSubPendingOn'
  } else if (running) {
    badgeClass = 'badge-ok'
    badgeKey = 'hypervisorBadgeActive'
    subKey = bootLaunch === 'off' ? 'hypervisorSubOffStillRunning' : 'hypervisorSubActive'
  } else if (host.whpx === 'hypervisor_off') {
    badgeClass = 'badge-warn'
    badgeKey = 'hypervisorBadgeOff'
    subKey = bootLaunch === 'auto' ? 'hypervisorSubOffRecordedOn' : 'hypervisorSubOff'
  } else if (host.whpx === 'missing') {
    badgeClass = 'badge-warn'
    badgeKey = 'whpxMissingShort'
    subKey = 'hypervisorSubMissing'
  }

  const actionKey: I18nKey = isUndo
    ? 'hypervisorActionUndo'
    : effectiveOn
      ? 'hypervisorActionDisable'
      : 'hypervisorActionEnable'
  const actionVariant: 'primary' | 'secondary' = !isUndo && !effectiveOn ? 'primary' : 'secondary'
  const disableBlockedByVMs = !targetEnable && hasBlockingWork
  const showHVCINotice = Boolean(host.hvci_enabled || host.vbs_running) && (pending === 'off' || running)

  const platformKnown = running || host.whpx === 'hypervisor_off'
  const bootStale = (bootLaunch === 'auto') !== running
  const stateLine = bootLaunch === '' || pending !== '' || !platformKnown
    ? ''
    : tr(bootStale ? 'hypervisorStateLineStale' : 'hypervisorStateLine', {
        boot: tr(bootLaunch === 'auto' ? 'hypervisorBadgeActive' : 'hypervisorBadgeOff'),
        run: tr(running ? 'hypervisorBadgeActive' : 'hypervisorBadgeOff'),
      })

  return {
    supported,
    gateEnabled,
    expanded: gateEnabled,
    badgeClass,
    badgeLabel: tr(badgeKey),
    subLabel: tr(subKey),
    stateLine,
    actionLabel: tr(actionKey),
    actionVariant,
    targetEnable,
    isUndo,
    disableBlockedByVMs,
    showHVCINotice,
  }
}

export function describeHostWHPX(
  locale: Locale,
  host: Pick<HostReport, 'whpx' | 'pending_hypervisor_boot' | 'os' | 'arch' | 'capabilities'>,
): HostWHPXSummary {
  const tr = (k: I18nKey) => t(locale, k)
  const caps = hostCapabilities(host)
  if (host.whpx === 'unsupported' || (caps.provider === 'whpx' && caps.virtualization === 'unsupported')) {
    return { short: tr('whpxUnsupportedShort'), hint: tr('whpxUnsupported'), tone: 'warn', canEnable: false }
  }
  if (host.pending_hypervisor_boot === 'auto') {
    return {
      short: tr('whpxPendingOnShort'),
      hint: tr('whpxPendingHint'),
      tone: 'warn',
      canEnable: false,
    }
  }
  if (host.pending_hypervisor_boot === 'off') {
    return {
      short: tr('whpxPendingOffShort'),
      hint: tr(host.whpx === 'ready' ? 'whpxPendingOffHint' : 'whpxPendingHint'),
      tone: 'warn',
      canEnable: false,
    }
  }
  switch (host.whpx) {
    case 'ready':
      return { short: tr('whpxReady'), hint: '', tone: 'ok', canEnable: false }
    case 'hypervisor_off':
      return { short: tr('whpxHvOffShort'), hint: tr('whpxHvOff'), tone: 'warn', canEnable: true }
    case 'missing':
      return { short: tr('whpxMissingShort'), hint: tr('whpxMissing'), tone: 'warn', canEnable: true }
    case 'no_hypervisor':
      return { short: tr('whpxNoHvShort'), hint: tr('whpxNoHv'), tone: 'warn', canEnable: false }
    default:
      return { short: tr('whpxUnsupportedShort'), hint: tr('whpxUnsupported'), tone: 'warn', canEnable: false }
  }
}

export function describeHostKVM(locale: Locale, kvm: string | undefined): {
  short: string
  hint: string
  tone: 'ok' | 'warn'
} {
  const tr = (k: I18nKey) => t(locale, k)
  switch (kvm) {
    case 'ready':
      return { short: tr('hostReady'), hint: '', tone: 'ok' }
    case 'missing':
      return { short: tr('kvmMissingShort'), hint: tr('kvmMissing'), tone: 'warn' }
    case 'permission':
      return { short: tr('kvmPermissionShort'), hint: tr('kvmPermission'), tone: 'warn' }
    case 'no_virt':
      return { short: tr('kvmNoVirtShort'), hint: tr('kvmNoVirt'), tone: 'warn' }
    case 'unsupported':
      return { short: tr('kvmUnsupportedShort'), hint: tr('kvmUnsupported'), tone: 'warn' }
    case 'probing':
    case undefined:
    case '':
      return { short: tr('hostProbing'), hint: '', tone: 'warn' }
    default:
      return { short: tr('hostNeedsAction'), hint: tr('kvmMissing'), tone: 'warn' }
  }
}

export function hostProviderLabel(caps: HostCapabilities, tr: (k: I18nKey) => string): string {
  switch (caps.provider) {
    case 'apple_vz':
      return tr('appleVirtualizationTitle')
    case 'whpx':
      return tr('whpxTitle')
    case 'kvm':
      return 'KVM'
    case 'none':
      return tr('hostVirtualization')
    default: {
      const exhaustive: never = caps.provider
      return exhaustive
    }
  }
}

/** Shared virtualization summary for HostView and Setup so KVM/WHPX/Apple VZ stay consistent. */
export function describeHostVirtualization(
  locale: Locale,
  host: Pick<HostReport, 'whpx' | 'kvm' | 'pending_hypervisor_boot' | 'os' | 'arch' | 'capabilities' | 'apple_virtualization'>,
  caps: HostCapabilities,
  hostReady: boolean,
): HostWHPXSummary {
  const tr = (k: I18nKey) => t(locale, k)
  switch (caps.provider) {
    case 'whpx':
      return describeHostWHPX(locale, host)
    case 'apple_vz':
      return {
        short: tr(hostReady ? 'hostReady' : caps.runner === 'probing' ? 'hostProbing' : 'hostNeedsAction'),
        hint: [tr('diagFindingNivfoldDesc'), host.apple_virtualization?.detail].filter(Boolean).join(' '),
        tone: hostReady ? 'ok' : 'warn',
        canEnable: false,
      }
    case 'kvm': {
      const kvm = describeHostKVM(locale, host.kvm)
      if (caps.virtualization === 'ready') {
        return { short: tr('hostReady'), hint: '', tone: 'ok', canEnable: false }
      }
      if (caps.virtualization === 'probing') {
        return { short: tr('hostProbing'), hint: kvm.hint, tone: 'warn', canEnable: false }
      }
      return { short: kvm.short, hint: kvm.hint, tone: 'warn', canEnable: false }
    }
    case 'none':
      return {
        short: tr(caps.virtualization === 'unsupported' ? 'kvmUnsupportedShort' : 'hostNeedsAction'),
        hint: caps.virtualization === 'unsupported' ? tr('kvmUnsupported') : '',
        tone: 'warn',
        canEnable: false,
      }
    default: {
      const exhaustive: never = caps.provider
      return exhaustive
    }
  }
}
