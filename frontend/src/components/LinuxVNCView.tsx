import React, { useEffect, useRef, useState } from 'react'
import RFB from '@novnc/novnc'
import { Camera, Maximize2, Minimize2 } from 'lucide-react'
import type { Locale } from '../types'
import { Button } from '../ui/controls'

/**
 * Embedded Linux VM display: connects to the VM's QEMU VNC-over-websocket
 * server (loopback only) with noVNC, so the guest screen renders live inside
 * the detail page instead of a separate QEMU window. Mouse and keyboard are
 * forwarded to the guest (usb-tablet + usb-kbd are attached by the launcher).
 *
 * Carries the same controls the macOS/Windows VM screens expose: a screenshot
 * button (calls the parent's copy action) and a fullscreen toggle that expands
 * the console to a page-level overlay (Esc or the button exits it).
 */
export const LinuxVNCView: React.FC<{
  locale: Locale
  wsPort: number
  className?: string
  onScreenshot?: () => void
}> = ({ locale, wsPort, className, onScreenshot }) => {
  const zh = locale === 'zh-CN'
  const tr = (zhText: string, enText: string) => (zh ? zhText : enText)
  const hostRef = useRef<HTMLDivElement | null>(null)
  const [status, setStatus] = useState<'connecting' | 'connected' | 'failed'>('connecting')
  const [attempt, setAttempt] = useState(0)
  const [isFullscreen, setIsFullscreen] = useState(false)

  useEffect(() => {
    const host = hostRef.current
    if (!host || !wsPort) return
    setStatus('connecting')
    host.innerHTML = ''
    let rfb: RFB | null = null
    let disposed = false
    const offline = () => {
      if (!disposed) setStatus('failed')
    }
    try {
      rfb = new RFB(host, `ws://127.0.0.1:${wsPort}/`, { shared: true, credentials: {} })
      rfb.scaleViewport = true
      rfb.resizeSession = false
      rfb.clipViewport = false
      rfb.focusOnClick = true
      rfb.showDotCursor = true
      rfb.background = '#111216'
      const client = rfb
      client.addEventListener('connect', () => {
        if (!disposed) setStatus('connected')
      })
      client.addEventListener('disconnect', offline)
      client.addEventListener('securityfailure', offline)
      client.addEventListener('desktopname', () => {
        /* guest window title, unused */
      })
    } catch {
      offline()
    }
    return () => {
      disposed = true
      try {
        rfb?.disconnect()
      } catch {
        /* already closed */
      }
      host.innerHTML = ''
    }
  }, [wsPort, attempt])

  // Esc exits the fullscreen overlay.
  useEffect(() => {
    if (!isFullscreen) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setIsFullscreen(false)
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [isFullscreen])

  return (
    <div
      className={`vm-vnc-wrap${isFullscreen ? ' is-fullscreen' : ''}${className ? ` ${className}` : ''}`}
      tabIndex={0}
      aria-label={tr('Linux 虚拟机控制台', 'Linux VM console')}
      onClick={(e) => e.stopPropagation()}
    >
      <div ref={hostRef} className="vm-vnc-host" />
      <div className="vm-vnc-toolbar">
        {onScreenshot && (
          <button
            type="button"
            className="vm-vnc-tool-btn"
            aria-label={tr('复制截图', 'Copy screenshot')}
            title={tr('复制截图', 'Copy screenshot')}
            onClick={onScreenshot}
          >
            <Camera size={14} aria-hidden="true" />
          </button>
        )}
        <button
          type="button"
          className="vm-vnc-tool-btn"
          aria-label={isFullscreen ? tr('退出全屏', 'Exit fullscreen') : tr('全屏', 'Fullscreen')}
          title={isFullscreen ? tr('退出全屏', 'Exit fullscreen') : tr('全屏', 'Fullscreen')}
          onClick={() => setIsFullscreen((f) => !f)}
        >
          {isFullscreen ? <Minimize2 size={14} aria-hidden="true" /> : <Maximize2 size={14} aria-hidden="true" />}
        </button>
      </div>
      {status !== 'connected' && (
        <div className="vm-vnc-overlay" role="status">
          <span className="vm-vnc-overlay-text">
            {status === 'connecting'
              ? tr('正在连接虚拟机画面…', 'Connecting to VM display…')
              : tr('无法连接内嵌画面（虚拟机可能由旧版本启动）', 'Cannot reach the embedded display (VM may be from an older build)')}
          </span>
          {status === 'failed' && (
            <Button variant="secondary" onClick={() => setAttempt((n) => n + 1)}>
              {tr('重试', 'Retry')}
            </Button>
          )}
        </div>
      )}
    </div>
  )
}
