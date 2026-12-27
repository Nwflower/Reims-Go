import React from 'react'
import { I18nKey, t } from '../i18n'
import { buildResolutionOptions } from '../lib/displayResolution'
import {
  FullscreenDisplayPreset,
  hidpiLooksLike,
  MEMORY_MARKS,
  memorySafeLimitGB,
  parseMemoryGB,
  recommendedCPUs,
  recommendedMemoryGB,
} from '../lib/format'
import type { CreateOpts, HostReport, Locale, VMNetworkMode } from '../types'
import { RangeField, ScreenArt, SetRow } from '../ui/settings'

export interface WizardPatchCallbacks {
  onPatchOpts: (patch: Partial<CreateOpts>) => void
  onChangeGraphics: (graphics: CreateOpts['graphics']) => void
  onSelectResolution: (value: string) => void
  onToggleBorderless: (borderless: boolean) => void
  onNetworkMode: (mode: VMNetworkMode) => void
  onDependencyBusy: (busy: boolean) => void
  onDependencyInstalled: () => void
  onPickDir: () => void
}

function resArt(r: string): React.ReactNode {
  const m = /^(\d+)\s*[x×]\s*(\d+)$/i.exec(r)
  return m ? <ScreenArt w={Number(m[1])} h={Number(m[2])} /> : <ScreenArt w={16} h={10} />
}

function computeHostLimits(host: HostReport, memory?: string) {
  const threads = Math.max(host.logical_cpus || 0, 1)
  const cpuRec = recommendedCPUs(host)
  const memRec = recommendedMemoryGB(host)
  const memSafe = memorySafeLimitGB(host)
  const memMax = Math.max(Math.floor((host.total_ram_gb || 16) * 0.85), memRec, 4)
  const memGB = Math.round(parseMemoryGB(memory) ?? memRec)
  return { threads, cpuRec, memRec, memSafe, memMax, memGB }
}

interface VCPURowProps {
  locale: Locale
  host: HostReport
  cpus: number | undefined
  onChange: (cpus: number) => void
  rowProps?: Partial<React.ComponentProps<typeof SetRow>>
}

export const VCPURangeRow: React.FC<VCPURowProps> = ({ locale, host, cpus, onChange, rowProps }) => {
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  const { threads, cpuRec } = computeHostLimits(host)
  const cpuOver = (cpus ?? 0) > threads - 2 && threads > 2
  return (
    <SetRow
      {...rowProps}
      title={tr('vcpus')}
      desc={cpuOver ? <span className="warn-text">{tr('cpuOverHint')}</span> : tr('cpuRecHint', { rec: cpuRec, n: threads })}
      block={
        <RangeField
          label={tr('vcpus')}
          value={cpus ?? cpuRec}
          min={1}
          max={threads}
          unit={tr('coresUnit')}
          onChange={onChange}
          recommend={[Math.min(4, cpuRec), cpuRec]}
          warnFrom={threads > 2 ? threads - 1 : undefined}
          marks={[1, 2, 4, 6, 8, 12, 16, 24, 32, 48, 64].concat(threads).map((n) => ({ value: n, label: String(n) }))}
        />
      }
    />
  )
}

interface MemoryRowProps {
  locale: Locale
  host: HostReport
  memory: string | undefined
  onChange: (memory: string) => void
  rowProps?: Partial<React.ComponentProps<typeof SetRow>>
}

export const MemoryRangeRow: React.FC<MemoryRowProps> = ({ locale, host, memory, onChange, rowProps }) => {
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  const { memRec, memSafe, memMax, memGB } = computeHostLimits(host, memory)
  return (
    <SetRow
      {...rowProps}
      title={tr('guestMemory')}
      desc={memGB > memSafe
        ? <span className="warn-text">{tr('memOverHint')}</span>
        : host.commit_avail_gb > 0
          ? tr('memCommitHint', { avail: host.commit_avail_gb.toFixed(1), rec: memRec })
          : tr('memRecHint', { rec: memRec, n: host.total_ram_gb.toFixed(0) })}
      block={
        <RangeField
          label={tr('guestMemory')}
          value={memGB}
          min={2}
          max={memMax}
          unit="GB"
          onChange={(gb) => onChange(`${gb}G`)}
          recommend={[Math.min(4, memRec), memRec]}
          warnFrom={memSafe + 1}
          marks={MEMORY_MARKS.concat(memMax).map((n) => ({ value: n, label: String(n) }))}
        />
      }
    />
  )
}

export function buildResolutionCards(params: {
  locale: Locale
  graphics: string | undefined
  autoPreset: FullscreenDisplayPreset
  activePresets: FullscreenDisplayPreset[]
  includeCustom?: boolean
}) {
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(params.locale, k, v)
  return buildResolutionOptions({
    graphics: params.graphics,
    autoPreset: params.autoPreset,
    activePresets: params.activePresets,
    includeCustom: params.includeCustom,
  }).map((item) => {
    if (item.kind === 'custom') {
      return {
        value: item.value,
        title: tr('resCustom'),
        sub: tr('resCustomSub'),
        art: <span className="screen-art custom" aria-hidden="true" />,
      }
    }
    const p = item.preset!
    if (item.kind === 'auto') {
      return {
        value: item.value,
        title: tr('resAuto'),
        sub: tr('resAutoSub', { res: p.label }),
        art: resArt(p.resolution),
        badges: [p.hidpi ? tr('hidpiPresetBadge') : '', p.scaleBadge ?? '', tr('recommendedBadge')].filter(Boolean),
      }
    }
    return {
      value: item.value,
      title: p.label,
      sub: p.hidpi ? hidpiLooksLike(p.resolution, tr) : undefined,
      art: resArt(p.resolution),
      badges: [
        p.hidpi ? tr('hidpiPresetBadge') : '',
        p.scaleBadge ?? '',
        p.native ? tr('resNativeBadge') : '',
        p.scaleToFit ? tr('resScaleToFitWindow') : '',
        p.recommended ? tr('recommendedBadge') : '',
      ].filter(Boolean),
    }
  })
}
