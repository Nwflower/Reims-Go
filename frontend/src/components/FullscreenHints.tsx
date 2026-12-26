import { t } from '../i18n'
import { useAppContext } from '../lib/appContext'
import { hostCapabilities } from '../lib/hostCapabilities'
import type { Locale } from '../types'

function exitHotkey(graphics?: string, hotkey?: string) {
  return graphics === 'vmware-svga' ? 'Ctrl+Alt+F' : hotkey
}

export function FullscreenLaunchHint({ graphics }: { graphics?: string }) {
  const { locale, state, fullscreenHotkey } = useAppContext()
  const caps = hostCapabilities(state?.host)
  const hotkey = exitHotkey(graphics, fullscreenHotkey)
  const resolution = t(locale, 'fullscreenDecoupledHint')
  if (!caps.windows_runtime) return resolution
  return <>
    {resolution}<br />
    {hotkey ? t(locale, 'fullscreenExitHotkey', { hotkey }) : <>
      {t(locale, 'fullscreenExitManual')}
      {caps.fullscreen_hotkey && <> {t(locale, 'fullscreenEnableShortcut')}</>}
    </>}
  </>
}

interface ShortcutProps {
  locale: Locale
  graphics?: string
  fullscreenHotkey?: string
  supported: boolean
}

export function VMShortcutBar({ locale, graphics, fullscreenHotkey, supported }: ShortcutProps) {
  const hotkey = exitHotkey(graphics, fullscreenHotkey)
  return (
    <div className="vm-shortcut-foot">
      <span className="vm-shortcut-item">
        <kbd className="vm-shortcut-kbd">Ctrl+Alt+Win</kbd>
        <span>{t(locale, 'shortcutBarRelease')}</span>
      </span>
      {supported && <>
        <span className="vm-shortcut-sep" aria-hidden="true">·</span>
        <span className="vm-shortcut-item">
          {hotkey && <kbd className="vm-shortcut-kbd">{hotkey}</kbd>}
          <span>{t(locale, hotkey ? 'toggleFullscreen' : 'fullscreenExitMenu')}</span>
        </span>
      </>}
    </div>
  )
}
