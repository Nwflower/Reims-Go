import { useEffect, useState } from 'react'
import { VMThumbnail } from '../types'
import { api } from '../wails'

/**
 * Live guest-frame stream for the embedded VM display. Pulls the backend's
 * GetVMFrame a few times a second while the VM runs, so macOS / Windows VMs
 * (whose display is reims-vgpu, with no VNC) still render live inside the
 * page. Returns the newest frame; null until the first one lands.
 *
 * Pulls are sequential (next request starts after the previous settles): a
 * frame costs ~80ms and QMP serves one client at a time, so overlapping
 * requests would just queue up and add latency. Each request also carries the
 * minimum gap so an instant failure (e.g. VM mid-shutdown) cannot spin.
 *
 * Linux VMs use noVNC instead (see LinuxVNCView) and should not use this.
 */
export function useVMFrameStream(driverID: string, name: string | null, running: boolean, fps = 15): VMThumbnail | null {
  const [frame, setFrame] = useState<VMThumbnail | null>(null)

  useEffect(() => {
    if (!name || !running) {
      setFrame(null)
      return
    }
    let live = true
    let timer: number | undefined
    const gap = Math.max(50, Math.round(1000 / fps))

    const pull = () => {
      if (!live) return
      if (document.hidden) {
        timer = window.setTimeout(pull, 250)
        return
      }
      const started = performance.now()
      api
        .GetVMFrame(driverID, name, 1280)
        .then((f) => {
          if (live && f?.data_url) setFrame(f)
        })
        .catch(() => {
          /* transient (e.g. QMP busy); keep the last frame */
        })
        .finally(() => {
          if (!live) return
          const spent = performance.now() - started
          timer = window.setTimeout(pull, Math.max(0, gap - spent))
        })
    }

    pull()
    return () => {
      live = false
      if (timer) window.clearTimeout(timer)
    }
  }, [driverID, name, running, fps])

  return frame
}
