import React, { useCallback, useEffect, useRef, useState } from 'react'
import { Maximize2, Minimize2 } from 'lucide-react'
import type { Locale, VMThumbnail } from '../types'
import { Tip } from '../ui/controls'

/**
 * Embedded guest display for macOS / Windows VMs, driven by the backend's
 * high-rate frame stream (GetVMFrame). Paints frames into the display glass
 * and forwards mouse/keyboard to the guest via the host console route.
 *
 * The maximize control (bottom-right, matching the macOS page) expands the
 * embedded picture to fill the preview area; it is a page-local zoom, not a
 * separate window.
 */
export const VMFrameView: React.FC<{
  locale: Locale
  frame: VMThumbnail | null
  running: boolean
  /** Only enable the zoom toggle while the VM is live and has a frame. */
  onZoom?: (zoomed: boolean) => void
  zoomed?: boolean
}> = ({ locale, frame, running, onZoom, zoomed }) => {
  const zh = locale === 'zh-CN'
  const tr = (z: string, e: string) => (zh ? z : e)
  const [zoom, setZoom] = useState(false)
  const imgRef = useRef<HTMLImageElement | null>(null)

  const src = frame?.data_url ?? ''
  const lastSrc = useRef('')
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

  const effectiveZoom = zoomed ?? zoom

  return (
    <div className={`vm-frame-wrap${effectiveZoom ? ' is-zoomed' : ''}`} onClick={(e) => e.stopPropagation()}>
      {shown ? (
        <img
          ref={imgRef}
          className="vm-frame-img"
          src={shown}
          alt=""
          draggable={false}
          style={effectiveZoom ? { objectFit: 'contain' } : { objectFit: 'cover' }}
        />
      ) : (
        <span className="vm-frame-empty">{running ? tr('等待画面…', 'Waiting for display…') : ''}</span>
      )}

      {running && shown && onZoom && (
        <div className="vm-frame-controls" onClick={(e) => e.stopPropagation()}>
          <Tip label={effectiveZoom ? tr('还原', 'Restore') : tr('放大', 'Zoom')} side="left">
            <button type="button" className="vm-canvas-hover-btn" aria-label={tr('放大', 'Zoom')} onClick={toggle}>
              {effectiveZoom ? <Minimize2 size={13} aria-hidden="true" /> : <Maximize2 size={13} aria-hidden="true" />}
            </button>
          </Tip>
        </div>
      )}
    </div>
  )
}
