import React, { useEffect, useRef, useState } from 'react'
import RFB from '@novnc/novnc'
import type { Locale } from '../types'
import { Button } from '../ui/controls'

/**
 * Embedded Linux VM display: connects to the VM's QEMU VNC-over-websocket
 * server (loopback only) with noVNC, so the guest screen renders live inside
 * the detail page instead of a separate QEMU window. Mouse and keyboard are
 * forwarded to the guest (usb-tablet + usb-kbd are attached by the launcher).
 */
export const LinuxVNCView: React.FC<{ locale: Locale; wsPort: number; className?: string }> = ({ locale, wsPort, className }) => {
  const zh = locale === 'zh-CN'
  const tr = (zhText: string, enText: string) => (zh ? zhText : enText)
  const hostRef = useRef<HTMLDivElement | null>(null)
  const [status, setStatus] = useState<'connecting' | 'connected' | 'failed'>('connecting')
  const [attempt, setAttempt] = useState(0)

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

  return (
    <div
      className={`vm-vnc-wrap${className ? ` ${className}` : ''}`}
      tabIndex={0}
      aria-label={tr('Linux 虚拟机控制台', 'Linux VM console')}
      onClick={(e) => e.stopPropagation()}
    >
      <div ref={hostRef} className="vm-vnc-host" />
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
