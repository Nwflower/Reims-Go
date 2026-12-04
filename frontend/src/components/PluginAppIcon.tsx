import {
  Boxes, Globe, Layers, Monitor, Palette, Puzzle,
} from 'lucide-react'
import React from 'react'
import { PermissionSpec, PluginIcon } from '../types'

export interface PluginVisualSource {
  id?: string
  kind?: string
  system?: boolean
  tier?: string
  icon?: PluginIcon
  locales?: string[]
  permissions?: Array<PermissionSpec | string>
}

export interface PluginVisual {
  tone: string
  icon: React.ReactNode
}

const ICON_SIZES = { sm: 16, md: 18, lg: 20 } as const

const PLUGIN_ICON_TONES = new Set([
  'indigo', 'purple', 'sky', 'rose', 'emerald', 'amber', 'teal', 'slate',
])

function normalizeTone(tone?: string): string {
  const t = (tone ?? '').trim().toLowerCase()
  return PLUGIN_ICON_TONES.has(t) ? t : ''
}

function toSafeSvgMaskUrl(raw?: string): string {
  const s = (raw ?? '').trim()
  if (!s) return ''
  const lower = s.toLowerCase()
  if (!lower.startsWith('<svg') || !lower.includes('</svg>')) return ''
  if (/<script\b|\bon[a-z]+\s*=|javascript:|<foreignobject\b/i.test(s)) return ''
  return `url("data:image/svg+xml,${encodeURIComponent(s)}")`
}

function fallbackVisual(src: PluginVisualSource, iconSize: number): PluginVisual {
  if (src.system) return { tone: 'indigo', icon: <Boxes size={iconSize} aria-hidden="true" /> }
  switch (src.kind) {
    case 'theme': return { tone: 'purple', icon: <Palette size={iconSize} aria-hidden="true" /> }
    case 'locale': return { tone: 'sky', icon: <Globe size={iconSize} aria-hidden="true" /> }
    case 'driver':
    case 'runtime': return { tone: 'indigo', icon: <Monitor size={iconSize} aria-hidden="true" /> }
  }
  const perms = new Set((src.permissions ?? []).map((x) => (typeof x === 'string' ? x : x.name)))
  if ((src.locales?.length ?? 0) > 0) {
    return { tone: 'sky', icon: <Globe size={iconSize} aria-hidden="true" /> }
  }
  if (perms.has('ui:script')) {
    return { tone: 'purple', icon: <Palette size={iconSize} aria-hidden="true" /> }
  }
  if (perms.has('driver:vm') || perms.has('runtime:provider')) {
    return { tone: 'indigo', icon: <Monitor size={iconSize} aria-hidden="true" /> }
  }
  if (src.tier === 'L3') {
    return { tone: 'slate', icon: <Layers size={iconSize} aria-hidden="true" /> }
  }
  return { tone: 'teal', icon: <Puzzle size={iconSize} aria-hidden="true" /> }
}

/**
 * Single visual resolver for both installed plugins (PluginInfo) and market
 * entries (MarketEntry), prioritizing declared icon tone + monochrome SVG
 * foreground with a kind-based fallback for legacy plugins.
 */
export function resolvePluginVisual(src: PluginVisualSource, iconSize = 20): PluginVisual {
  const fb = fallbackVisual(src, iconSize)
  const tone = normalizeTone(src.icon?.tone) || fb.tone
  const maskUrl = toSafeSvgMaskUrl(src.icon?.svg)
  if (maskUrl) {
    const style: React.CSSProperties = {
      width: iconSize,
      height: iconSize,
      WebkitMaskImage: maskUrl,
      maskImage: maskUrl,
    }
    return {
      tone,
      icon: <span className="plugin-app-icon-svg" style={style} aria-hidden="true" />,
    }
  }
  return { tone, icon: fb.icon }
}

/** App Store-inspired squircle icon tile shared by Market, Installed and Setup. */
export const PluginAppIcon: React.FC<{
  plugin?: PluginVisualSource
  kind?: string
  size?: 'sm' | 'md' | 'lg'
}> = ({ plugin, kind, size = 'lg' }) => {
  const vis = resolvePluginVisual(plugin ?? { kind }, ICON_SIZES[size])
  const sizeCls = size === 'lg' ? '' : ` is-${size}`
  return <div className={`plugin-app-icon tone-${vis.tone}${sizeCls}`}>{vis.icon}</div>
}
