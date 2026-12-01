import React, { useId } from 'react'

/**
 * A VM's icon: its macOS major version as frosted-glass digits over soft
 * folds of colour. Drawn here, with our own palettes; no Apple artwork.
 * The glass is the background itself, blurred and brightened inside the
 * digits' outline. Without a known version it shows the name's first letter.
 */

type Palette = [string, string, string, string]

const PALETTES: Record<number, Palette> = {
  27: ['#ffe9d6', '#f2a472', '#c85a48', '#4a2b5e'], // golden gate: warm gold → vermilion → twilight plum
  26: ['#f6e8cf', '#ebc8b4', '#a597d8', '#5450b4'], // sand → rose → lavender
  15: ['#ddf2e8', '#86ccb8', '#3f8ea3', '#22446e'], // mint → teal
  14: ['#ffe5d2', '#f5a48d', '#d6688f', '#6a3f8e'], // peach → coral → plum
  13: ['#fff1cc', '#f7b95e', '#df7140', '#83372b'], // cream → amber
  12: ['#e4ecff', '#91b1f4', '#5b70df', '#2f3592'], // ice → blue
  11: ['#e5f5ff', '#88c9ee', '#3f86d0', '#233f88'], // sky → ocean
}
const FUTURE: Palette[] = [
  ['#f3e9ff', '#c6a8f0', '#7d6ad8', '#3c348f'],
  ['#e8f7f0', '#9fd8c0', '#4f9fa6', '#2a4f73'],
  ['#fff0e0', '#f3b98d', '#d77a74', '#6e3f72'],
]
const NEUTRAL: Palette = ['#eef0f4', '#c9ceda', '#8d95a9', '#4b5266']

function paletteFor(major: number | null): Palette {
  if (major === null) return NEUTRAL
  if (PALETTES[major]) return PALETTES[major]
  if (major > 26) return FUTURE[(major - 27) % FUTURE.length]
  return PALETTES[11]
}

function initial(name: string): string {
  const ch = Array.from(name.trim().replace(/^macos[\s_-]*/i, ''))[0] ?? '?'
  return ch.toUpperCase()
}

const SHAPES = {
  // width, height, font size, weight, glass blur, rim width, shadow blur;
  // glass: how much white the digits add; shade: how dark the drop under them.
  tile: { w: 64, h: 64, size: 38, weight: 700, blur: 2.4, rim: 2.2, shadow: 1.6, glass: 1.6, shade: 0.7 },
  screen: { w: 160, h: 100, size: 76, weight: 600, blur: 3.6, rim: 1.1, shadow: 2.4, glass: 1, shade: 0.36 },
}

export const VersionArt: React.FC<{
  major: number | null
  name: string
  shape: 'tile' | 'screen'
  className?: string
}> = ({ major, name, shape, className }) => {
  const id = useId().replace(/[^a-zA-Z0-9_-]/g, '')
  const p = paletteFor(major)
  const s = SHAPES[shape]
  const label = major !== null ? String(major) : initial(name)
  const size = label.length > 2 ? s.size * 0.72 : label.length === 1 ? s.size * 1.08 : s.size
  const text = {
    x: s.w / 2,
    y: s.h / 2 + size * 0.04,
    textAnchor: 'middle' as const,
    dominantBaseline: 'central' as const,
    fontSize: size,
    fontWeight: s.weight,
    letterSpacing: label.length > 1 ? -size * 0.04 : 0,
    style: { fontFamily: 'var(--font-sans)', fontVariantNumeric: 'tabular-nums' as const },
  }
  const sx = s.w / 100
  const sy = s.h / 100

  return (
    <svg className={className} viewBox={`0 0 ${s.w} ${s.h}`} preserveAspectRatio="xMidYMid slice" aria-hidden="true">
      <defs>
        <linearGradient id={`${id}bg`} x1="0" y1="0" x2="1" y2="1">
          <stop offset="0" stopColor={p[0]} />
          <stop offset="0.38" stopColor={p[1]} />
          <stop offset="0.72" stopColor={p[2]} />
          <stop offset="1" stopColor={p[3]} />
        </linearGradient>
        <linearGradient id={`${id}hi`} x1="0" y1="0" x2="0" y2="1">
          <stop offset="0" stopColor="#ffffff" stopOpacity="0.62" />
          <stop offset="1" stopColor="#ffffff" stopOpacity="0" />
        </linearGradient>
        <linearGradient id={`${id}sh`} x1="0" y1="0" x2="1" y2="1">
          <stop offset="0" stopColor={p[3]} stopOpacity="0" />
          <stop offset="1" stopColor={p[3]} stopOpacity="0.6" />
        </linearGradient>
        <linearGradient id={`${id}gl`} x1="0" y1="0" x2="0.4" y2="1">
          <stop offset="0" stopColor="#ffffff" stopOpacity={Math.min(1, 0.62 * s.glass)} />
          <stop offset="0.55" stopColor="#ffffff" stopOpacity={Math.min(1, 0.22 * s.glass)} />
          <stop offset="1" stopColor="#ffffff" stopOpacity={Math.min(1, 0.34 * s.glass)} />
        </linearGradient>
        <linearGradient id={`${id}rim`} x1="0" y1="0" x2="0.3" y2="1">
          <stop offset="0" stopColor="#ffffff" stopOpacity="0.98" />
          <stop offset="0.6" stopColor="#ffffff" stopOpacity="0.45" />
          <stop offset="1" stopColor="#ffffff" stopOpacity="0.8" />
        </linearGradient>
        <filter id={`${id}blur`} x="-20%" y="-20%" width="140%" height="140%">
          <feGaussianBlur stdDeviation={s.blur} />
        </filter>
        <filter id={`${id}soft`} x="-30%" y="-30%" width="160%" height="160%">
          <feGaussianBlur stdDeviation={s.shadow} />
        </filter>
        <clipPath id={`${id}clip`}>
          <text {...text}>{label}</text>
        </clipPath>
        <g id={`${id}scene`}>
          <rect width={s.w} height={s.h} fill={`url(#${id}bg)`} />
          <g transform={`scale(${sx} ${sy})`}>
            <path d="M-5 40 C16 14 40 60 70 32 S104 8 105 6 L105 -5 L-5 -5 Z" fill={`url(#${id}hi)`} />
            <path d="M-5 58 C24 30 54 80 105 36 L105 50 C56 90 26 46 -5 72 Z" fill="#ffffff" fillOpacity="0.2" />
            <path d="M-5 74 C22 50 52 94 80 64 S104 46 105 46 L105 105 L-5 105 Z" fill={`url(#${id}sh)`} />
            <path d="M-5 58 C24 30 54 80 105 36" fill="none" stroke="#ffffff" strokeOpacity="0.55" strokeWidth="0.7" vectorEffect="non-scaling-stroke" />
          </g>
        </g>
      </defs>

      <use href={`#${id}scene`} />
      {/* A soft shade under the digits so they lift off the background. */}
      <text {...text} y={text.y + size * 0.05} fill={p[3]} fillOpacity={s.shade} filter={`url(#${id}soft)`}>{label}</text>
      {/* The glass: the scene blurred and brightened, seen through the digits. */}
      <g clipPath={`url(#${id}clip)`}>
        <use href={`#${id}scene`} filter={`url(#${id}blur)`} />
        <rect width={s.w} height={s.h} fill={`url(#${id}gl)`} />
      </g>
      <text {...text} fill="none" stroke={`url(#${id}rim)`} strokeWidth={s.rim} />
    </svg>
  )
}
