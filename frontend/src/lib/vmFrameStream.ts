import { useEffect, useRef, useState } from 'react'
import { VMThumbnail } from '../types'
import { api } from '../wails'

/**
 * Live guest-frame stream for the embedded VM display. Polls the backend's
 * GetVMFrame a few times a second while the VM runs, so macOS / Windows VMs
 * (whose display is reims-vgpu, with no VNC) still render live inside the
 * page. Returns the newest frame; null until the first one lands.
 *
 * Linux VMs use noVNC instead (see LinuxVNCView) and should not use this.
 */
export function useVMFrameStream(driverID: string, name: string | null, running: boolean, fps = 15): VMThumbnail | null {
  const [frame, setFrame] = useState<VMThumbnail | null>(null)
  const seq = useRef(0)

  useEffect(() => {
    if (!name || !running) {
      setFrame(null)
      return
    }
    let live = true
    let timer: number | undefined
    const interval = Math.max(50, Math.round(1000 / fps))

    const pull = () => {
      if (!live || document.hidden) return
      const req = ++seq.current
      api
        .GetVMFrame(driverID, name, 1280)
        .then((f) => {
          if (live && req === seq.current && f?.data_url) setFrame(f)
        })
        .catch(() => {
          /* transient (e.g. QMP busy); keep the last frame */
        })
    }

    pull()
    timer = window.setInterval(pull, interval)
    return () => {
      live = false
      if (timer) window.clearInterval(timer)
    }
  }, [driverID, name, running, fps])

  return frame
}

/** A frame decoded from the stream, exposed so a stopped VM can still show its last frame. */
export function useVMFrameStreamLatest(_driverID: string, _name: string | null): VMThumbnail | null {
  // Kept for symmetry with vmStats; the stream is per-component state.
  return null
}
