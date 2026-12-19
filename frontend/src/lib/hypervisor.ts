import '../i18n/domains/settings.gen'
import { I18nKey, t } from '../i18n'
import { vmRefKey } from './vmRef'
import { hostCapabilities } from './hostCapabilities'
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
  host: Pick<HostReport, 'whpx' | 'pending_hypervisor_boot' | 'hypervisor_boot_launch' | 'hvci_enabled' | 'vbs_running'>,
  config: Pick<Config, 'enable_hypervisor_switch'>,
  hasBlockingWork: boolean,
): HypervisorSettingsView {
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  const supported = host.whpx !== 'unsupported'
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
