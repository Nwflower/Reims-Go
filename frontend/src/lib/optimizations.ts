import '../i18n/domains/settings.gen'
import { I18nKey, t } from '../i18n'
import { Locale, Optimization, OptimizationStatus } from '../types'

type KernelIrqchipMode = 'auto' | 'on' | 'off'

export function findOptimization(list: Optimization[] | undefined, id: string): Optimization | undefined {
  return (list ?? []).find((o) => o.id === id)
}

export function optBadgeClass(status: OptimizationStatus | undefined): string {
  switch (status) {
    case 'recommended':
    case 'auto':
      return 'badge-ok'
    case 'experimental':
      return 'badge-warn'
    case 'available':
      return 'badge-accent'
    default:
      return ''
  }
}

export function optStatusLabel(locale: Locale, status: OptimizationStatus | undefined): string {
  const keyMap: Record<OptimizationStatus, I18nKey> = {
    recommended: 'optRecommended',
    available: 'optAvailable',
    experimental: 'optExperimental',
    auto: 'optAuto',
    unavailable: 'optUnavailable',
  }
  return t(locale, keyMap[status ?? 'unavailable'])
}

export function kernelIrqchipHint(locale: Locale, opt: Optimization | undefined): string {
  if (!opt) return t(locale, 'optKernelIrqchipUnavailable')
  if (opt.status === 'recommended') return t(locale, 'optKernelIrqchipRec')
  if (opt.status === 'experimental') return t(locale, 'optKernelIrqchipExp')
  if (opt.detail === 'win10-needs-patch') return t(locale, 'optKernelIrqchipWin10NoPatch')
  if (opt.detail && opt.detail.startsWith('0x')) return t(locale, 'optKernelIrqchipNestedErr', { code: opt.detail })
  return t(locale, 'optKernelIrqchipUnavailable')
}

const IRQCHIP_RE = /(?:^|\s)-machine\s+kernel-irqchip=(on|off)(?=\s|$)/i
const INLINE_IRQCHIP_RE = /\bkernel-irqchip=(on|off)\b/i

export function parseKernelIrqchip(extraArgs: string | undefined): KernelIrqchipMode {
  const raw = (extraArgs ?? '').trim()
  const m = raw.match(IRQCHIP_RE) ?? raw.match(INLINE_IRQCHIP_RE)
  if (!m) return 'auto'
  return m[1].toLowerCase() === 'on' ? 'on' : 'off'
}

export function applyKernelIrqchip(extraArgs: string | undefined, mode: KernelIrqchipMode): string {
  const cleaned = (extraArgs ?? '')
    .replace(/(?:^|\s)-machine\s+kernel-irqchip=(?:on|off)(?=\s|$)/gi, ' ')
    .replace(/\s+/g, ' ')
    .trim()
  if (mode === 'auto') return cleaned
  const flag = `-machine kernel-irqchip=${mode}`
  return cleaned ? `${cleaned} ${flag}` : flag
}
