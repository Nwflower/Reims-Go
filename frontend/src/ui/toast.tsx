import * as RToast from '@radix-ui/react-toast'
import { AlertTriangle, Check, CircleCheck, CircleX, X } from 'lucide-react'
import { HostIcon } from './themeVisuals'
import { emitThemeEvent } from '../lib/themeEngine'
import React, { useCallback, useState } from 'react'
import { parseAppError, t } from '../i18n'
import type { Locale } from '../types'
import { IconButton } from './controls'

export interface ToastInput {
  kind: 'ok' | 'warning' | 'error'
  title: string
  description?: string
  errorCode?: string
  rawDetail?: string
  detailsLabel?: string
  copyDetailsLabel?: string
  action?: { label: string; onClick: () => void }
}

/** An error toast: the message, with the raw details folded for bug reports. */
export function errorToast(locale: Locale, title: string, e: unknown): ToastInput {
  const parsed = parseAppError(e)
  return {
    kind: 'error',
    title,
    description: parsed.summary,
    errorCode: parsed.code,
    rawDetail: parsed.rawDetail,
    detailsLabel: t(locale, 'errRawDetailsToggle'),
    copyDetailsLabel: t(locale, 'errCopyDetails'),
  }
}

interface ToastItem extends ToastInput {
  id: number
}

let seq = 1

export function useToasts() {
  const [items, setItems] = useState<ToastItem[]>([])
  const push = useCallback((input: ToastInput) => {
    setItems((prev) => [...prev.slice(-3), { ...input, id: seq++ }])
    emitThemeEvent('toast.shown', { kind: input.kind, title: input.title })
  }, [])
  const remove = useCallback((id: number) => setItems((prev) => prev.filter((i) => i.id !== id)), [])
  return { items, push, remove }
}

interface ToastCardProps {
  item: ToastItem
  onRemove: (id: number) => void
  closeLabel: string
}

const ToastCard: React.FC<ToastCardProps> = ({ item, onRemove, closeLabel }) => {
  const [expanded, setExpanded] = useState(false)
  const [copied, setCopied] = useState(false)

  const copyDiagnostic = () => {
    const full = [
      item.errorCode ? `[${item.errorCode}] ${item.title}` : item.title,
      item.description,
      item.rawDetail,
    ]
      .filter(Boolean)
      .join('\n')
    navigator.clipboard
      ?.writeText(full)
      .then(() => {
        setCopied(true)
        window.setTimeout(() => setCopied(false), 1500)
      })
      .catch((e) => console.warn('[toast] clipboard write failed:', e))
  }

  return (
    <RToast.Root
      className={`toast rg-p-toast ${item.kind}${item.rawDetail || item.action ? ' has-extra' : ''}`}
      data-tone={item.kind}
      duration={expanded ? 600_000 : item.kind !== 'ok' ? 10_000 : item.action ? 8000 : 3000}
      onOpenChange={(open) => {
        if (!open) onRemove(item.id)
      }}
    >
      <div className="toast-main-row">
        {item.kind === 'ok' ? (
          <CircleCheck size={16} aria-hidden="true" />
        ) : item.kind === 'warning' ? (
          <HostIcon name="warning"><AlertTriangle size={16} aria-hidden="true" /></HostIcon>
        ) : (
          <HostIcon name="error"><CircleX size={16} aria-hidden="true" /></HostIcon>
        )}
        <div className="toast-text">
          <div className="toast-title-row">
            <RToast.Title className="toast-title">{item.title}</RToast.Title>
            {item.errorCode && <span className="toast-code selectable">{item.errorCode}</span>}
          </div>
          {item.description && (
            <RToast.Description className="toast-desc">{item.description}</RToast.Description>
          )}
        </div>
        {item.action && !item.rawDetail && (
          <RToast.Action asChild altText={item.action.label}>
            <button type="button" className="btn rg-p-button" onClick={item.action.onClick}>
              {item.action.label}
            </button>
          </RToast.Action>
        )}
        <RToast.Close asChild>
          <IconButton small label={closeLabel} icon={<X size={14} aria-hidden="true" />} tipSide="top" />
        </RToast.Close>
      </div>
      {(item.rawDetail || (item.action && item.rawDetail)) && (
        <div className="toast-footer">
          {item.rawDetail && (
            <details
              className="toast-details"
              onClick={(e) => e.stopPropagation()}
              onToggle={(e) => setExpanded(e.currentTarget.open)}
            >
              <summary>{item.detailsLabel}</summary>
              <div className="toast-details-body selectable">{item.rawDetail}</div>
              {item.copyDetailsLabel && (
                <button type="button" className="toast-copy-btn" onClick={copyDiagnostic}>
                  {copied ? <Check size={12} aria-hidden="true" /> : null}
                  <span>{item.copyDetailsLabel}</span>
                </button>
              )}
            </details>
          )}
          {item.action && (
            <RToast.Action asChild altText={item.action.label}>
              <button type="button" className="btn rg-p-button toast-action-btn" onClick={item.action.onClick}>
                {item.action.label}
              </button>
            </RToast.Action>
          )}
        </div>
      )}
    </RToast.Root>
  )
}

interface ToasterProps {
  items: ToastItem[]
  onRemove: (id: number) => void
  closeLabel: string
  dir?: 'ltr' | 'rtl'
}

export const Toaster: React.FC<ToasterProps> = ({ items, onRemove, closeLabel, dir = 'ltr' }) => (
  <RToast.Provider swipeDirection={dir === 'rtl' ? 'left' : 'right'}>
    {items.map((item) => (
      <ToastCard key={item.id} item={item} onRemove={onRemove} closeLabel={closeLabel} />
    ))}
    <RToast.Viewport className="toast-viewport" />
  </RToast.Provider>
)
