// Theme visuals from uiApi 2.0 (see docs/plugin-architecture.md): icon
// overrides, the brand mark, and declarative decorations rendered into slot
// anchors (`data-rg-slot`) and full-window layers (`data-rg-layer`).
// With the built-in theme none of this injects anything.
import React, { createContext, useContext, useEffect, useMemo, useState } from 'react'
import { createPortal } from 'react-dom'
import { locText } from '../i18n'
import { matchDecorationState, themeAssetURL } from '../lib/themeEngine'
import type { UIStateSnapshot } from '../lib/uiSdk'
import { UI_CONTRACT_ICONS, UI_CONTRACT_LAYERS, UI_CONTRACT_SLOTS, type UIContractIcon } from '../styles/ui-contract'
import type { ActiveThemePayload, Locale, ThemeDecoration } from '../types'

const DEFAULT_BRAND_MARK = '/logo.svg'
const KNOWN_ICONS = new Set<string>(UI_CONTRACT_ICONS)
const KNOWN_TARGETS = new Set<string>([...UI_CONTRACT_SLOTS, ...UI_CONTRACT_LAYERS])

interface ThemeVisuals {
  brandMarkURL: string
  icons: Partial<Record<UIContractIcon, string>>
}

const EMPTY: ThemeVisuals = { brandMarkURL: DEFAULT_BRAND_MARK, icons: {} }
const ThemeVisualsContext = createContext<ThemeVisuals>(EMPTY)

function isBuiltin(payload: ActiveThemePayload | null): boolean {
  return !payload?.theme || payload.theme_id === 'builtin.theme.default'
}

function resolveThemeVisuals(payload: ActiveThemePayload | null): ThemeVisuals {
  if (isBuiltin(payload)) return EMPTY
  const th = payload!.theme!
  const icons: Partial<Record<UIContractIcon, string>> = {}
  for (const [name, rel] of Object.entries(th.icons ?? {})) {
    const url = KNOWN_ICONS.has(name) ? themeAssetURL(payload, rel) : null
    if (url) icons[name as UIContractIcon] = url
  }
  return { brandMarkURL: themeAssetURL(payload, th.brandMark) ?? DEFAULT_BRAND_MARK, icons }
}

export const ThemeVisualsProvider: React.FC<{ payload: ActiveThemePayload | null; children: React.ReactNode }> = ({ payload, children }) => {
  const value = useMemo(() => resolveThemeVisuals(payload), [payload])
  return <ThemeVisualsContext.Provider value={value}>{children}</ThemeVisualsContext.Provider>
}

function useThemeVisuals(): ThemeVisuals {
  return useContext(ThemeVisualsContext)
}

type IconChild = React.ReactElement<{ size?: number | string; 'data-rg-icon'?: string }>

/**
 * A host icon a theme can replace by name (ui-contract UI_CONTRACT_ICONS).
 * The child is the built-in icon; both carry `data-rg-icon` for styling.
 */
export const HostIcon: React.FC<{ name: UIContractIcon; size?: number; children: IconChild }> = ({ name, size: sizeProp, children }) => {
  const { icons } = useThemeVisuals()
  const url = icons[name]
  if (!url) return React.cloneElement(children, { 'data-rg-icon': name })
  const size = sizeProp ?? Number(children.props.size ?? 16)
  return (
    <span
      className="rg-icon"
      data-rg-icon={name}
      aria-hidden="true"
      style={{ width: size, height: size, ['--rg-icon' as string]: `url("${url}")` }}
    />
  )
}

/** The product mark, replaceable by a theme's `brandMark`. */
export const BrandMark: React.FC<{ className: string }> = ({ className }) => {
  const { brandMarkURL } = useThemeVisuals()
  return <img className={className} src={brandMarkURL} alt="" aria-hidden="true" />
}

interface DecorationProps {
  urls: string[]
  fps: number
  reducedMotion: boolean
  width?: number
  height?: number
  alt: string
}

const DecorationImage: React.FC<DecorationProps> = ({ urls, fps, reducedMotion, width, height, alt }) => {
  const [frame, setFrame] = useState(0)
  const animate = urls.length > 1 && !reducedMotion
  useEffect(() => {
    setFrame(0)
    if (!animate) return
    const id = window.setInterval(() => setFrame((f) => (f + 1) % urls.length), 1000 / Math.min(30, Math.max(1, fps || 8)))
    return () => window.clearInterval(id)
  }, [animate, fps, urls.join('|')])
  return (
    <img
      className="rg-decoration"
      src={urls[animate ? frame : 0]}
      width={width || undefined}
      height={height || undefined}
      alt={alt}
      aria-hidden={alt ? undefined : true}
      draggable={false}
    />
  )
}

const anchorSelector = (target: string) => `[data-rg-slot="${CSS.escape(target)}"], [data-rg-layer="${CSS.escape(target)}"]`

/**
 * Renders the active theme's decorations into every matching anchor. Anchors
 * that repeat per VM (`nav.item.trailing`) evaluate states against that VM.
 */
export const ThemeDecorations: React.FC<{ payload: ActiveThemePayload | null; snap: UIStateSnapshot; locale: Locale }> = ({ payload, snap, locale }) => {
  const decorations: ThemeDecoration[] = isBuiltin(payload)
    ? []
    : (payload!.theme!.decorations ?? []).filter((d) => KNOWN_TARGETS.has(d.slot))
  const targets = useMemo(() => [...new Set(decorations.map((d) => d.slot))], [decorations.map((d) => d.slot).join('|')])
  const [anchors, setAnchors] = useState<Record<string, Element[]>>({})

  // Anchors come and go with views; rescan once per frame after DOM changes.
  useEffect(() => {
    if (targets.length === 0) {
      setAnchors({})
      return
    }
    let raf = 0
    const scan = () => {
      raf = 0
      const next: Record<string, Element[]> = {}
      for (const target of targets) next[target] = Array.from(document.querySelectorAll(anchorSelector(target)))
      setAnchors((prev) => {
        const same = targets.every((tg) => (prev[tg]?.length ?? 0) === next[tg].length && next[tg].every((el, i) => prev[tg][i] === el))
        return same ? prev : next
      })
    }
    scan()
    const obs = new MutationObserver(() => {
      if (!raf) raf = requestAnimationFrame(scan)
    })
    obs.observe(document.body, { childList: true, subtree: true })
    return () => {
      obs.disconnect()
      if (raf) cancelAnimationFrame(raf)
    }
  }, [targets.join('|')])

  if (decorations.length === 0) return null
  const reducedMotion = snap.motion === 'reduced'
  const portals: React.ReactNode[] = []
  for (const dec of decorations) {
    for (const [i, anchor] of (anchors[dec.slot] ?? []).entries()) {
      // Per-VM anchors read the VM's own state from the enclosing item.
      const item = (anchor as HTMLElement).closest<HTMLElement>('[data-vm-state]')
      const itemSnap = item && (anchor as HTMLElement).dataset.rgKey ? { ...snap, vmState: item.dataset.vmState ?? '', busy: item.dataset.busy === 'true' } : snap
      const st = matchDecorationState(dec, itemSnap)
      if (!st) continue
      const frames = (st.frames ?? []).map((f) => themeAssetURL(payload, f)).filter((u): u is string => !!u)
      const asset = themeAssetURL(payload, st.asset)
      const urls = frames.length > 0 ? frames : asset ? [asset] : []
      if (urls.length === 0) continue
      portals.push(createPortal(
        <DecorationImage
          urls={urls}
          fps={st.fps ?? 0}
          reducedMotion={reducedMotion}
          width={dec.width}
          height={dec.height}
          alt={dec.alt ? locText(dec.alt, locale, '') : ''}
        />,
        anchor,
        `${dec.id}:${i}`,
      ))
    }
  }
  return <>{portals}</>
}
