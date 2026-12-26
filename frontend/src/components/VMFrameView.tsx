import React, { useCallback, useEffect, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { Camera, Maximize2, Minimize2 } from 'lucide-react'
import type { Locale, VMThumbnail } from '../types'
import { Tip } from '../ui/controls'

/**
 * Embedded guest display for macOS / Windows VMs, driven by the backend's
 * high-rate frame stream (GetVMFrame). Paints frames into the display glass
 * and offers the same bottom-right hover controls as the macOS page: copy
 * screenshot and zoom.
 *
 * The maximize control enlarges the embedded picture into a page-level
 * overlay (not a separate window and not OS fullscreen); Escape restores it.
 */
export const VMFrameView: React.FC<{
  locale: Locale
  frame: VMThumbnail | null
  running: boolean
  /** Copy a screenshot of the current frame. */
  onScreenshot?: () => void
  /** Toggle the page-local zoom. */
  onZoom?: (zoomed: boolean) => void
}> = ({ locale, frame, running, onScreenshot, onZoom }) => {
  const zh = locale === 'zh-CN'
  const tr = (z: string, e: string) => (zh ? z : e)
  const [zoom, setZoom] = useState(false)
  const lastSrc = useRef('')

  const src = frame?.data_url ?? ''
  useEffect(() => {
    if (src) lastSrc.current = src
  }, [src])
  const shown = src || lastSrc.current

  const toggle = useCallback(() => {
    setZoom((z) => {
      const next = !z
      onZoom?.(next)
      return next
    })
  }, [onZoom])

  useEffect(() => {
    if (!zoom) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        setZoom(false)
        onZoom?.(false)
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [zoom, onZoom])

  const hasControls = running && !!shown

  const body = (
    <div
      className={`vm-frame-wrap${zoom ? ' is-zoomed' : ''}`}
      onClick={(e) => e.stopPropagation()}
    >
      {shown ? (
        <img className="vm-frame-img" src={shown} alt="" draggable={false} />
      ) : (
        <span className="vm-frame-empty">{running ? tr('等待画面…', 'Waiting for display…') : ''}</span>
      )}

      {hasControls && (
        <div className="vm-frame-controls" onClick={(e) => e.stopPropagation()}>
          {onScreenshot && (
            <Tip label={tr('复制截图', 'Copy screenshot')} side="top">
              <button
                type="button"
                className="vm-canvas-hover-btn"
                aria-label={tr('复制截图', 'Copy screenshot')}
                onClick={onScreenshot}
              >
                <Camera size={13} aria-hidden="true" />
              </button>
            </Tip>
          )}
          <Tip label={zoom ? tr('还原', 'Restore') : tr('放大', 'Zoom')} side="left">
            <button
              type="button"
              className="vm-canvas-hover-btn"
              aria-label={zoom ? tr('还原', 'Restore') : tr('放大', 'Zoom')}
              onClick={toggle}
            >
              {zoom ? <Minimize2 size={13} aria-hidden="true" /> : <Maximize2 size={13} aria-hidden="true" />}
            </button>
          </Tip>
        </div>
      )}
    </div>
  )

  // Zoomed view lives at the document root so the preview container's clipping
  // and transforms cannot crop it.
  return zoom ? createPortal(body, document.body) : body
}
