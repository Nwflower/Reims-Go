import { RefObject, useEffect, useRef, useState } from 'react'
import { api } from '../wails'

/**
 * Native window embedding for a running VM's own display window (macOS /
 * Windows VMs on a Linux X11 session). The backend reparents the VM's vGPU
 * window into the app window at a rectangle the page reports, so the guest
 * screen is rendered live inside the preview area — no frame relay.
 *
 * The rectangle is in app-window pixels: CSS pixels × devicePixelRatio. When
 * `zoomed` is set the embedded window fills the page except a bottom strip
 * that keeps the page's own controls visible.
 */

const ZOOM_BAR = 56

let supportedPromise: Promise<boolean> | null = null
function embedSupported(): Promise<boolean> {
  if (!supportedPromise) {
    supportedPromise = Promise.resolve(api.VMEmbedSupported?.())
      .then((v) => v === true)
      .catch(() => false)
  }
  return supportedPromise
}

export interface NativeEmbedRect {
  x: number
  y: number
  w: number
  h: number
}

function measure(target: HTMLElement | null, zoomed: boolean): NativeEmbedRect | null {
  const dpr = window.devicePixelRatio || 1
  if (zoomed) {
    return {
      x: 0,
      y: 0,
      w: Math.max(1, Math.round(window.innerWidth * dpr)),
      h: Math.max(1, Math.round((window.innerHeight - ZOOM_BAR) * dpr)),
    }
  }
  if (!target) return null
  const r = target.getBoundingClientRect()
  if (r.width < 8 || r.height < 8) return null
  return {
    x: Math.round(r.left * dpr),
    y: Math.round(r.top * dpr),
    w: Math.round(r.width * dpr),
    h: Math.round(r.height * dpr),
  }
}

/**
 * Returns true while the VM window is embedded natively. When false the page
 * keeps its frame-stream preview.
 */
export function useNativeEmbed(opts: {
  driverID: string
  name: string
  running: boolean
  zoomed: boolean
  targetRef: RefObject<HTMLElement | null>
}): boolean {
  const { driverID, name, running, zoomed, targetRef } = opts
  const [embedded, setEmbedded] = useState(false)
  const zoomedRef = useRef(zoomed)
  zoomedRef.current = zoomed

  // Embed on mount / when the VM starts, detach when the page leaves or the VM
  // stops. Runs once per (vm, running) pair; rect updates are a separate effect.
  useEffect(() => {
    if (!running || !name) {
      setEmbedded(false)
      return
    }
    let live = true
    embedSupported().then(async (ok) => {
      if (!live || !ok) return
      // A freshly started QEMU window may take a moment to appear on X11;
      // retry briefly so the embedded console attaches without falling back.
      for (let attempt = 0; attempt < 12 && live; attempt++) {
        const rect = measure(targetRef.current, zoomedRef.current)
        if (rect) {
          try {
            await api.EmbedVMWindow(driverID, name, rect.x, rect.y, rect.w, rect.h)
            if (live) setEmbedded(true)
            return
          } catch {
            // window not ready yet — try again shortly
          }
        }
        await new Promise((r) => setTimeout(r, 250))
      }
    })
    return () => {
      live = false
      // Detach is idempotent; calling it when nothing is embedded is a no-op.
      void api.DetachVMWindow?.().catch(() => {})
      setEmbedded(false)
    }
  }, [driverID, name, running, targetRef])

  // Keep the embedded rectangle in sync with layout: scroll, window resize,
  // element resize and the zoom toggle.
  useEffect(() => {
    if (!embedded) return
    let last = ''
    const sync = () => {
      const rect = measure(targetRef.current, zoomedRef.current)
      if (!rect) return
      const key = `${rect.x},${rect.y},${rect.w},${rect.h}`
      if (key === last) return
      last = key
      void api.MoveVMWindow?.(rect.x, rect.y, rect.w, rect.h).catch(() => {})
    }
    sync()
    const ro = new ResizeObserver(sync)
    if (targetRef.current) ro.observe(targetRef.current)
    window.addEventListener('resize', sync)
    window.addEventListener('scroll', sync, true)
    // Layout shifts (sidebar, panels) can move the target without resizing it;
    // a slow poll catches those cheaply.
    const poll = window.setInterval(sync, 500)
    return () => {
      ro.disconnect()
      window.removeEventListener('resize', sync)
      window.removeEventListener('scroll', sync, true)
      window.clearInterval(poll)
    }
  }, [embedded, zoomed, targetRef])

  return embedded
}
