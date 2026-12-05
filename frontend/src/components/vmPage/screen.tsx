import { AppWindow, Camera, Play } from 'lucide-react'
import React, { useEffect, useRef, useState } from 'react'
import { VMThumbnail } from '../../types'
import { api } from '../../wails'
import { Tip } from '../../ui/controls'

/**
 * Screen thumbnail (thumbnail_flow.go): a fresh frame every 15 s while the VM
 * runs, otherwise the last frame saved. Skipped while this window is hidden;
 * the backend also skips it while the VM's own window is in front.
 */
export function useVMThumbnail(driverID: string, name: string, running: boolean, thumbnails: boolean): VMThumbnail | null {
  const [thumb, setThumb] = useState<VMThumbnail | null>(null)
  useEffect(() => { setThumb(null) }, [driverID, name])
  useEffect(() => {
    if (!thumbnails) return
    let live = true
    const pull = () => {
      if (document.hidden) return
      api.GetVMThumbnail(driverID, name)
        .then((t) => { if (live && t?.data_url) setThumb(t) })
        .catch((e) => console.warn('[vm] GetVMThumbnail failed:', e))
    }
    pull()
    const timer = running ? window.setInterval(pull, 15000) : undefined
    return () => { live = false; if (timer) window.clearInterval(timer) }
  }, [driverID, name, running, thumbnails])
  return thumb
}

/**
 * The VM's own screen as its picture (as UTM and Parallels do): live while it
 * runs (click to bring its window forward; a camera button copies a
 * screenshot), the last frame dimmed while it is stopped (hover shows a start
 * button), and its macOS version artwork until a frame exists. Each new frame
 * fades in over the previous one.
 */
export const VMScreen: React.FC<{
  thumb: VMThumbnail | null
  art: React.ReactNode
  running: boolean
  startLabel: string
  showLabel: string
  shotLabel: string
  onStart?: () => void
  onShow?: () => void
  onScreenshot?: () => void
}> = ({ thumb, art, running, startLabel, showLabel, shotLabel, onStart, onShow, onScreenshot }) => {
  const prev = useRef<string>('')
  const shown = thumb?.data_url ?? ''
  const under = prev.current !== shown ? prev.current : ''
  useEffect(() => { prev.current = shown }, [shown])

  // The page's own buttons are the keyboard path; the screen is a pointer shortcut.
  const act = onShow ?? onStart
  const overlay = onShow ? (
    <span className="vm-screen-chip" aria-hidden="true"><AppWindow size={13} /> {showLabel}</span>
  ) : onStart ? (
    <span className="vm-screen-play" aria-hidden="true"><Play size={18} fill="currentColor" /></span>
  ) : null

  return (
    <div
      className={`vm-display-unit${act ? ' is-actionable' : ''}`}
      onClick={act}
      title={onShow ? showLabel : onStart ? startLabel : undefined}
    >
      <div
        className={`vm-screen${running ? ' is-live' : ' is-idle'}`}
        style={shown && under ? { backgroundImage: `url(${under})` } : undefined}
      >
        {shown ? <img key={thumb?.captured_at} className="vm-screen-img" src={shown} alt="" draggable={false} /> : art}
        {running && <span className="vm-screen-live" aria-hidden="true" />}
        {running && shown && onScreenshot && (
          <Tip label={shotLabel} side="left">
            <button
              type="button"
              className="vm-screen-shot"
              aria-label={shotLabel}
              onClick={(e) => { e.stopPropagation(); onScreenshot() }}
            >
              <Camera size={14} aria-hidden="true" />
            </button>
          </Tip>
        )}
        {overlay}
      </div>
      <div className="vm-display-stand" aria-hidden="true" />
    </div>
  )
}
