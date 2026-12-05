import { useEffect, useState } from 'react'
import { events } from '../wails'

export type ThemeMode = 'light' | 'dark' | 'system'

function useMediaQuery(query: string): boolean {
  const [matches, setMatches] = useState(() => !!window.matchMedia?.(query).matches)
  useEffect(() => {
    const mq = window.matchMedia?.(query)
    if (!mq) return
    const onChange = (e: MediaQueryListEvent) => setMatches(e.matches)
    mq.addEventListener('change', onChange)
    return () => mq.removeEventListener('change', onChange)
  }, [query])
  return matches
}

/**
 * Light or dark, from the user's choice, Windows and what the active theme
 * supports. The choice is remembered per user.
 */
export function useAppearance(supported: 'light' | 'dark' | 'both') {
  const [mode, setMode] = useState<ThemeMode>(() => {
    try {
      const saved = localStorage.getItem('reims-go-theme')
      if (saved === 'dark' || saved === 'light') return saved
    } catch (e) {
      console.warn('[app] read theme preference failed:', e)
    }
    return 'system'
  })
  const sysDark = useMediaQuery('(prefers-color-scheme: dark)')
  const reducedMotion = useMediaQuery('(prefers-reduced-motion: reduce)')

  const canLight = supported !== 'dark'
  const canDark = supported !== 'light'
  const themeMode: ThemeMode = !canDark ? 'light' : !canLight ? 'dark' : mode
  const theme: 'light' | 'dark' = themeMode === 'system' ? (sysDark ? 'dark' : 'light') : themeMode

  useEffect(() => {
    document.documentElement.dataset.theme = theme
    events.emitTheme(theme)
  }, [theme])

  useEffect(() => {
    document.documentElement.dataset.motion = reducedMotion ? 'reduced' : 'full'
  }, [reducedMotion])

  const setThemeMode = (next: ThemeMode) => {
    setMode(next)
    try {
      if (next === 'system') localStorage.removeItem('reims-go-theme')
      else localStorage.setItem('reims-go-theme', next)
    } catch (e) {
      console.warn('[app] persist theme preference failed:', e)
    }
  }

  return { theme, themeMode, canLight, canDark, setThemeMode, reducedMotion }
}
