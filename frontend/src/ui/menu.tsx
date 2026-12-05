import * as Menu from '@radix-ui/react-dropdown-menu'
import { Ellipsis } from 'lucide-react'
import React, { useRef, useState } from 'react'
import { localeDir } from '../i18n'
import { hasVisibleDialog } from '../lib/dialogState'
import type { Locale } from '../types'
import { Tip } from './controls'

interface Props {
  locale: Locale
  label: string
  small?: boolean
  /** Runs when the menu closes; returns true after moving focus itself. */
  onCloseFocus?: () => boolean
  /** The menu's items. */
  children: React.ReactNode
}

/**
 * An ellipsis button with a menu. Focus returns to the button only after
 * keyboard use: after a click it would pop the button's tooltip, and an item
 * that opened a dialog needs the focus there.
 */
export const ActionMenu: React.FC<Props> = ({ locale, label, small, onCloseFocus, children }) => {
  const [open, setOpen] = useState(false)
  const openedByPointer = useRef(false)
  const closedByPointer = useRef(false)

  return (
    <Menu.Root
      dir={localeDir(locale)}
      open={open}
      onOpenChange={(next) => {
        if (next) closedByPointer.current = false
        setOpen(next)
      }}
    >
      <Tip label={label} disabled={open}>
        <Menu.Trigger asChild>
          <button
            type="button"
            className={`icon-btn rg-p-icon-button${small ? ' sm' : ''}`}
            aria-label={label}
            onPointerDown={() => { openedByPointer.current = true }}
            onKeyDown={(e) => {
              if (e.key === 'Enter' || e.key === ' ' || e.key === 'ArrowDown') openedByPointer.current = false
            }}
          >
            <Ellipsis size={small ? 14 : 15} />
          </button>
        </Menu.Trigger>
      </Tip>
      <Menu.Portal>
        <Menu.Content
          className="menu rg-p-menu"
          align="end"
          sideOffset={4}
          collisionPadding={8}
          onPointerDownCapture={(e) => {
            if (!(e.target as HTMLElement | null)?.closest('[data-disabled]')) closedByPointer.current = true
          }}
          onKeyDownCapture={() => { closedByPointer.current = false }}
          onPointerDownOutside={() => { closedByPointer.current = true }}
          onCloseAutoFocus={(e) => {
            if (onCloseFocus?.() || openedByPointer.current || closedByPointer.current || hasVisibleDialog()) e.preventDefault()
          }}
        >
          {children}
        </Menu.Content>
      </Menu.Portal>
    </Menu.Root>
  )
}
