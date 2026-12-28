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
 *
 * When the VM's own window is embedded natively over the glass (see
 * useNativeEmbed) the controls inside the glass would be covered by it, so the
 * page renders them outside and passes hideControls; the zoom state is then
 * controlled by the page.
 */
export const VMFrameView: React.FC<{
  locale: Locale
  frame: VMThumbnail | null
  running: boolean
  /** Hide the in-glass controls (a native window covers the glass). */
  hideControls?: boolean
  /** Controlled zoom state; when omitted the view tracks it itself. */
  zoomed?: boolean
  /** Toggle the page-local zoom. */
  onZoom?: (zoomed: boolean) => void
  /** Copy a screenshot of the current frame. */
  onScreenshot?: () => void
}> = ({ locale, frame, running, hideControls, zoomed, onZoom, onScreenshot }) => {
  const zh = locale === 'zh-CN'
  const tr = (z: string, e: string) => (zh ? z : e)
  const [zoom, setZoom] = useState(false)
  const lastSrc = useRef('')

  const src = frame?.data_url ?? ''
  useEffect(() => {
    if (src) lastSrc.current = src
  }, [src])
  const shown = src || lastSrc.current

  const effectiveZoom = zoomed ?? zoom
  const toggle = useCallback(() => {
    const next = !effectiveZoom
    if (zoomed === undefined) setZoom(next)
    onZoom?.(next)
  }, [effectiveZoom, zoomed, onZoom])

  useEffect(() => {
    if (!effectiveZoom) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        if (zoomed === undefined) setZoom(false)
        onZoom?.(false)
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [effectiveZoom, zoomed, onZoom])

  const hasControls = running && !!shown && !hideControls

  const body = (
    <div
      className={`vm-frame-wrap${effectiveZoom ? ' is-zoomed' : ''}`}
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
          <Tip label={effectiveZoom ? tr('还原', 'Restore') : tr('放大', 'Zoom')} side="left">
            <button
              type="button"
              className="vm-canvas-hover-btn"
              aria-label={effectiveZoom ? tr('还原', 'Restore') : tr('放大', 'Zoom')}
              onClick={toggle}
            >
              {effectiveZoom ? <Minimize2 size={13} aria-hidden="true" /> : <Maximize2 size={13} aria-hidden="true" />}
            </button>
          </Tip>
        </div>
      )}
    </div>
  )

  // Zoomed view lives at the document root so the preview container's clipping
  // and transforms cannot crop it. With a native window covering the glass the
  // page enlarges that window instead, so no HTML overlay is drawn.
  return effectiveZoom && !hideControls ? createPortal(body, document.body) : body
}
