import { AlertTriangle, Archive, ArrowDown, ChevronDown, ChevronUp, Copy, Eraser, LoaderCircle, Pause, RefreshCw, X } from 'lucide-react'
import React, { useCallback, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { shortcut } from '../lib/shortcuts'
import { t } from '../i18n'
import type { VMLogMode } from '../lib/endpoints'
import { LogLine, countLogLines, formatLogLines, formatSelectedLogRows, isLargeLogPayload } from '../lib/logs'
import { taskDetail, taskInstallerPhase, taskStopAction, taskTitle } from '../lib/tasks'
import { HostReport, Locale, Task } from '../types'
import { Button, IconButton, Tip } from '../ui/controls'
import { Modal } from '../ui/dialog'
import { HostIcon } from '../ui/themeVisuals'

export type LogTab = 'app' | 'serial' | 'qemu'

interface Props {
  locale: Locale
  resetRequest: number
  open: boolean
  onToggle: () => void
  tab: LogTab
  onTab: (tab: LogTab) => void
  lines: LogLine[]
  unseenErrors: number
  onClear: () => void
  vmLog: string
  logMode: VMLogMode
  onRefreshVMLog: () => void
  task: Task | null
  runningTasks: number
  onCancelTask: (id: string) => void
  host?: HostReport
  runningVMs?: number
  onCopy?: (text: string) => void
  onExportDiagnostics?: () => void
  exportingDiagnostics?: boolean
  /** False when virtualization or the runtime needs attention; the bar then leads with a link to the host page. */
  hostReady?: boolean
  onOpenHost?: () => void
}

/** Sticks to the bottom until the user scrolls up; offers "jump to latest" then. */
function useStickToBottom(dep: unknown, active: boolean) {
  const ref = useRef<HTMLDivElement>(null)
  const [stuck, setStuck] = useState(true)

  useLayoutEffect(() => {
    const el = ref.current
    if (el && active && stuck) el.scrollTop = el.scrollHeight
  }, [dep, active, stuck])

  const onScroll = () => {
    const el = ref.current
    if (!el) return
    setStuck(el.scrollHeight - el.scrollTop - el.clientHeight < 24)
  }
  const jump = useCallback(() => {
    const el = ref.current
    if (el) el.scrollTop = el.scrollHeight
    setStuck(true)
  }, [])
  return { ref, stuck, onScroll, jump }
}

const LogRow = React.memo(({ line }: { line: LogLine }) => (
  <div className={`log-line ${line.level}`}>
    <span className="log-ts">{line.ts}</span>
    <span className="log-src">{line.source}</span>
    <span className="log-msg">{line.line}</span>
  </div>
))
LogRow.displayName = 'LogRow'

const LOG_HEIGHT_KEY = 'reims-go-log-height'
const DEFAULT_LOG_HEIGHT = 240
const MIN_LOG_HEIGHT = 120
const MAX_LOG_HEIGHT = 520

export const LogPanel: React.FC<Props> = ({
  locale, resetRequest, open, onToggle, tab, onTab, lines, unseenErrors, onClear, vmLog, logMode, onRefreshVMLog,
  task, runningTasks, onCancelTask, host, runningVMs = 0, onCopy, onExportDiagnostics, exportingDiagnostics = false, hostReady = true, onOpenHost,
}) => {
  const tr = (k: Parameters<typeof t>[1], v?: Record<string, string | number>) => t(locale, k, v)
  const [query, setQuery] = useState('')
  const [errorsOnly, setErrorsOnly] = useState(false)
  const [largeCopyPending, setLargeCopyPending] = useState<{ text: string; lines: number } | null>(null)

  const q = query.trim().toLowerCase()
  const filteredLines = useMemo(() => {
    return lines.filter((l) => {
      if (errorsOnly && l.level !== 'error' && l.level !== 'warn') return false
      if (q && !l.line.toLowerCase().includes(q) && !l.source.toLowerCase().includes(q)) return false
      return true
    })
  }, [lines, errorsOnly, q])
  // Same element list while the lines are unchanged, so an App re-render for
  // something else doesn't rebuild up to MAX_LOG_LINES rows; a new line renders
  // just its own row (LogRow is memoised on the line object).
  const rows = useMemo(() => filteredLines.map((l) => <LogRow key={l.id} line={l} />), [filteredLines])

  const filteredText = useMemo(() => {
    const raw = vmLog
    if (!q || !raw) return raw
    return raw.split('\n').filter((line) => line.toLowerCase().includes(q)).join('\n')
  }, [tab, vmLog, q])

  const requestCopy = (text: string) => {
    if (!text || !onCopy) return
    if (onExportDiagnostics && isLargeLogPayload(text)) {
      setLargeCopyPending({ text, lines: countLogLines(text) })
      return
    }
    onCopy(text)
  }

  const copyVisible = () => {
    if (!onCopy) return
    const txt = tab === 'app' ? formatLogLines(filteredLines) : filteredText
    if (txt) requestCopy(txt)
  }

  const handleBodyCopy = (e: React.ClipboardEvent<HTMLDivElement>) => {
    const sel = window.getSelection()
    if (!sel || sel.isCollapsed || sel.rangeCount === 0) return
    const range = sel.getRangeAt(0)
    if (!e.currentTarget.contains(range.commonAncestorContainer)) return

    if (tab === 'app') {
      const lineEls = Array.from(e.currentTarget.querySelectorAll<HTMLElement>('.log-line')).filter((el) => {
        try {
          return range.intersectsNode(el)
        } catch (err) {
          console.warn('[logPanel] selection intersectsNode failed:', err)
          return false
        }
      })
      if (lineEls.length >= 2) {
        const normalized = formatSelectedLogRows(
          lineEls.map((el) => ({
            ts: el.querySelector('.log-ts')?.textContent ?? '',
            source: el.querySelector('.log-src')?.textContent ?? '',
            line: el.querySelector('.log-msg')?.textContent ?? '',
          })),
        )
        if (onExportDiagnostics && isLargeLogPayload(normalized)) {
          e.preventDefault()
          setLargeCopyPending({ text: normalized, lines: countLogLines(normalized) })
          return
        }
        e.preventDefault()
        e.clipboardData.setData('text/plain', normalized)
        return
      }
    }

    const selectedText = sel.toString()
    if (onExportDiagnostics && isLargeLogPayload(selectedText)) {
      e.preventDefault()
      setLargeCopyPending({ text: selectedText, lines: countLogLines(selectedText) })
    }
  }

  const content = tab === 'app' ? filteredLines : filteredText
  const { ref, stuck, onScroll, jump } = useStickToBottom(content, open)
  useLayoutEffect(() => {
    if (!resetRequest) return
    setQuery('')
    setErrorsOnly(false)
    jump()
  }, [resetRequest, jump])

  const memPct = Math.max(0, Math.min(100, host?.memory_load_pct ?? 0))
  const usedMemGB = host && host.total_ram_gb > 0 ? Math.max(0, host.total_ram_gb - host.avail_ram_gb) : 0
  const memTone = memPct >= 90 ? ' high' : memPct >= 80 ? ' warn' : ''
  const lowDisk = !!host && host.free_disk_gb > 0 && host.free_disk_gb < 30
  // "D:\Data\reims-go" → "D:": the drive VM disks and snapshots grow on.
  const dataDrive = /^([A-Za-z]:)/.exec(host?.data_root ?? '')?.[1]?.toUpperCase() ?? ''

  const [height, setHeight] = useState<number>(() => {
    try {
      const saved = Number(localStorage.getItem(LOG_HEIGHT_KEY))
      if (Number.isFinite(saved) && saved >= MIN_LOG_HEIGHT && saved <= MAX_LOG_HEIGHT) return saved
    } catch (e) {
      console.warn('[logPanel] read persisted height failed:', e)
    }
    return DEFAULT_LOG_HEIGHT
  })
  const persistHeight = (value: number) => {
    try {
      localStorage.setItem(LOG_HEIGHT_KEY, String(value))
    } catch (e) {
      console.warn('[logPanel] persist height failed:', e)
    }
  }
  const [dragging, setDragging] = useState(false)
  const dragRef = useRef<{ startY: number; startH: number } | null>(null)

  const onResizeDown = (e: React.PointerEvent<HTMLDivElement>) => {
    e.preventDefault()
    e.currentTarget.setPointerCapture(e.pointerId)
    dragRef.current = { startY: e.clientY, startH: height }
    setDragging(true)
  }
  const onResizeMove = (e: React.PointerEvent<HTMLDivElement>) => {
    if (!dragRef.current) return
    const next = Math.min(MAX_LOG_HEIGHT, Math.max(MIN_LOG_HEIGHT, Math.round(dragRef.current.startH + (dragRef.current.startY - e.clientY))))
    setHeight(next)
  }
  const onResizeUp = (e: React.PointerEvent<HTMLDivElement>) => {
    if (!dragRef.current) return
    dragRef.current = null
    setDragging(false)
    if (e.currentTarget.hasPointerCapture(e.pointerId)) e.currentTarget.releasePointerCapture(e.pointerId)
    persistHeight(height)
  }

  return (
    <div className="logs rg-p-logpanel">
      {open && (
        <div
          className="log-resize-handle"
          role="separator"
          tabIndex={0}
          aria-orientation="horizontal"
          aria-label={tr('resizeLogPanel')}
          aria-valuemin={MIN_LOG_HEIGHT}
          aria-valuemax={MAX_LOG_HEIGHT}
          aria-valuenow={height}
          data-dragging={dragging}
          onPointerDown={onResizeDown}
          onPointerMove={onResizeMove}
          onPointerUp={onResizeUp}
          onPointerCancel={onResizeUp}
          onKeyDown={(e) => {
            if (e.key !== 'ArrowUp' && e.key !== 'ArrowDown') return
            e.preventDefault()
            const delta = e.key === 'ArrowUp' ? 24 : -24
            const next = Math.min(MAX_LOG_HEIGHT, Math.max(MIN_LOG_HEIGHT, height + delta))
            setHeight(next)
            persistHeight(next)
          }}
          onDoubleClick={() => {
            setHeight(DEFAULT_LOG_HEIGHT)
            persistHeight(DEFAULT_LOG_HEIGHT)
          }}
        >
          <span className="log-resize-pill" aria-hidden="true" />
        </div>
      )}
      <div className="logbar rg-p-statusbar">
        <span className="rg-slot-inline" data-rg-slot="statusbar.left" />
        {task ? (
          <>
            <Tip
              label={[
                taskInstallerPhase(task) === 'queued' ? tr('installersQueuedDesc') : task.step,
                taskDetail(task),
              ].filter(Boolean).join(' · ') || taskTitle(locale, task)}
              side="top"
            >
              <span className="task" tabIndex={0}>
                <LoaderCircle size={14} className="spin" aria-hidden="true" />
                <span className="task-label">
                  {runningTasks > 1 ? t(locale, 'tasksRunning', { n: runningTasks }) : taskTitle(locale, task)}
                </span>
                {task.percent >= 0 && (
                  <>
                    <span className="progress rg-p-progress" aria-hidden="true">
                      <span className="progress-fill" style={{ transform: `scaleX(${Math.max(0, Math.min(1, task.percent / 100))})` }} />
                    </span>
                    <span className="task-pct">{Math.floor(task.percent)}%</span>
                  </>
                )}
              </span>
            </Tip>
            {task.cancelable && (() => {
              const stop = taskStopAction(locale, task)
              return (
                <IconButton
                  small
                  tipSide="top"
                  label={stop.label}
                  icon={stop.kind === 'cancel' ? <X size={14} /> : <Pause size={14} />}
                  onClick={() => onCancelTask(task.id)}
                />
              )
            })()}
          </>
        ) : host ? (
          // Host at a glance: a problem first (only when there is one), then
          // memory, the data drive and running VMs. "Label value" pairs with
          // thin rules between them; exact figures live in the tooltips.
          <div className="status-telemetry">
            {!hostReady && onOpenHost && (
              <Tip side="top" label={tr('footerHostIssueTip')}>
                <button type="button" className="status-metric status-issue" onClick={onOpenHost}>
                  <HostIcon name="warning"><AlertTriangle size={12} aria-hidden="true" /></HostIcon>
                  <span>{tr('footerHostIssue')}</span>
                </button>
              </Tip>
            )}
            {host.memory_usage_known && host.total_ram_gb > 0 && (
              <Tip
                side="top"
                label={tr('footerMemTip', {
                  used: usedMemGB.toFixed(1),
                  total: host.total_ram_gb.toFixed(1),
                  avail: host.avail_ram_gb.toFixed(1),
                })}
              >
                <span className={`status-metric${memTone}`} tabIndex={0}>
                  <span className="status-label">{tr('footerMemLabel')}</span>
                  <span className="status-value">{tr('footerMemValue', { used: usedMemGB.toFixed(1), total: host.total_ram_gb.toFixed(0) })}</span>
                  <span className="status-mini-bar" aria-hidden="true">
                    <span className={`status-mini-fill${memTone}`} style={{ transform: `scaleX(${memPct / 100})` }} />
                  </span>
                </span>
              </Tip>
            )}
            {host.free_disk_gb > 0 && (
              <Tip side="top" label={tr('footerDiskTip', { dir: host.data_root })}>
                <span className={`status-metric${lowDisk ? ' warn' : ''}`} tabIndex={0}>
                  <span className="status-label">{dataDrive || tr('footerDiskLabel')}</span>
                  <span className="status-value">{tr('footerDiskValue', { gb: host.free_disk_gb.toFixed(0) })}</span>
                </span>
              </Tip>
            )}
            {runningVMs > 0 && (
              <span className="status-metric ok">
                <span className="status status-running" aria-hidden="true" />
                <span className="status-value">{tr('footerRunningVMs', { n: runningVMs })}</span>
              </span>
            )}
          </div>
        ) : null}
        <span className="spacer" />
        {open && (
          <>
            <input
              type="search"
              className="log-filter-input"
              value={query}
              placeholder={tr('logSearchPlaceholder')}
              aria-label={tr('logSearchPlaceholder')}
              spellCheck={false}
              onChange={(e) => setQuery(e.target.value)}
            />
            {tab === 'app' && (
              <button
                type="button"
                className="log-filter-pill"
                aria-pressed={errorsOnly}
                onClick={() => setErrorsOnly((v) => !v)}
              >
                {tr('logErrorsOnly')}
              </button>
            )}
            <div
              className="tabs rg-p-tabs"
              role="tablist"
              onKeyDown={(e) => {
                if (e.key !== 'ArrowRight' && e.key !== 'ArrowLeft') return
                e.preventDefault()
                const hasSerialTab = logMode === 'serial' || logMode === 'fyrun'
                const order: LogTab[] = hasSerialTab ? ['app', 'serial', 'qemu'] : logMode === 'driver' ? ['app', 'qemu'] : ['app']
                const cur = Math.max(0, order.indexOf(tab))
                const isRTL = getComputedStyle(e.currentTarget).direction === 'rtl'
                const delta = (e.key === 'ArrowRight') !== isRTL ? 1 : -1
                const next = order[(cur + delta + order.length) % order.length]
                onTab(next)
                const btns = e.currentTarget.querySelectorAll<HTMLButtonElement>('[role="tab"]')
                btns[order.indexOf(next)]?.focus()
              }}
            >
              <button type="button" role="tab" className="tab rg-p-tab" tabIndex={tab === 'app' ? 0 : -1} aria-selected={tab === 'app'} onClick={() => onTab('app')}>
                {tr('logActivity')}
              </button>
              {(logMode === 'serial' || logMode === 'fyrun') && (
                <button
                  type="button"
                  role="tab"
                  className="tab rg-p-tab"
                  tabIndex={tab === 'serial' ? 0 : -1}
                  aria-selected={tab === 'serial'}
                  title={logMode === 'fyrun' ? 'fyrun-serial.log' : 'serial.log'}
                  onClick={() => onTab('serial')}
                >
                  {tr(logMode === 'fyrun' ? 'logFyRunSerial' : 'logSerial')}
                </button>
              )}
              {logMode !== 'app' && (
                <button
                  type="button"
                  role="tab"
                  className="tab rg-p-tab"
                  tabIndex={tab === 'qemu' ? 0 : -1}
                  aria-selected={tab === 'qemu'}
                  title={logMode === 'fyrun' ? 'fyrun.log' : logMode === 'serial' ? 'qemu.log' : undefined}
                  onClick={() => onTab('qemu')}
                >
                  {tr(logMode === 'fyrun' ? 'logFyRun' : logMode === 'driver' ? 'logDriver' : 'logQemu')}
                </button>
              )}
            </div>
          </>
        )}
        {open && onCopy && (
          <IconButton small tipSide="top" label={tr('logCopy')} icon={<Copy size={14} />} onClick={copyVisible} />
        )}
        {open && onExportDiagnostics && (
          <Button
            className="log-export-btn"
            icon={<Archive size={13} aria-hidden="true" />}
            busy={exportingDiagnostics}
            onClick={onExportDiagnostics}
          >
            {tr('logExportDiagnostics')}
          </Button>
        )}
        {open && tab === 'app' && lines.length > 0 && (
          <IconButton small tipSide="top" label={tr('clear')} icon={<Eraser size={14} />} onClick={onClear} />
        )}
        {open && tab !== 'app' && (
          <IconButton small tipSide="top" label={tr('refresh')} icon={<RefreshCw size={14} />} onClick={onRefreshVMLog} />
        )}
        <span className="rg-slot-inline" data-rg-slot="statusbar.right" />
        {!open && unseenErrors > 0 && <span className="badge rg-p-badge badge-error" aria-hidden="true">{unseenErrors}</span>}
        <Tip label={open ? tr('collapseLogs') : tr('expandLogs')} shortcut={shortcut('L')} side="top">
          <button
            type="button"
            className="log-toggle-btn"
            onClick={onToggle}
            aria-expanded={open}
            aria-label={open ? tr('collapseLogs') : tr('expandLogs')}
          >
            <span>{tr('logButton')}</span>
            {open ? <ChevronDown size={14} aria-hidden="true" /> : <ChevronUp size={14} aria-hidden="true" />}
          </button>
        </Tip>
      </div>

      {open && (
        <div className="logs-body-wrap">
          <div className="logs-body" style={{ height }} ref={ref} onScroll={onScroll} onCopy={handleBodyCopy} role="log" aria-live="off">
            {tab === 'app'
              ? (filteredLines.length === 0
                  ? <span className="muted">{tr('logsEmpty')}</span>
                  : rows)
              : (filteredText || <span className="muted">{tr('logsEmpty')}</span>)}
          </div>
          {!stuck && (
            <Button className="jump-latest" icon={<ArrowDown size={14} />} onClick={jump}>
              {tr('jumpLatest')}
            </Button>
          )}
        </div>
      )}
      {largeCopyPending && onExportDiagnostics && (
        <Modal
          className="sm"
          tone="neutral"
          title={tr('logLargeCopyTitle')}
          closeLabel={tr('close')}
          onClose={() => setLargeCopyPending(null)}
        >
          <div className="dialog-body dialog-prose">
            <p>{tr('logLargeCopyDesc', { n: largeCopyPending.lines })}</p>
          </div>
          <div className="dialog-foot">
            <Button
              onClick={() => {
                const pending = largeCopyPending
                setLargeCopyPending(null)
                if (onCopy) onCopy(pending.text)
              }}
            >
              {tr('logCopyAnyway')}
            </Button>
            <Button
              variant="primary"
              busy={exportingDiagnostics}
              onClick={() => {
                setLargeCopyPending(null)
                onExportDiagnostics()
              }}
            >
              {tr('logExportDiagnostics')}
            </Button>
          </div>
        </Modal>
      )}
    </div>
  )
}
