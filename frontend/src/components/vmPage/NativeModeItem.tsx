import * as Menu from '@radix-ui/react-dropdown-menu'
import { Maximize2 } from 'lucide-react'
import { nativeModeLabel } from '../../i18n/nativeMode'
import type { Locale, VMAction } from '../../types'

export function NativeModeItem({ locale, busy, onAction }: {
  locale: Locale
  busy: boolean
  onAction: (action: VMAction) => void
}) {
  return (
    <Menu.Item className="menu-item rg-p-menu-item" disabled={busy} onSelect={() => onAction('startNativeMode')}>
      <Maximize2 size={14} aria-hidden="true" /> {nativeModeLabel(locale)}
    </Menu.Item>
  )
}
