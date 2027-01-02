import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import type { LogTab } from '../components/LogPanel'
import { I18nKey, parseAppError, t } from '../i18n'
import type { VMLogMode } from './endpoints'
import { LogBuffer, type LogLine } from './logs'
import { publishPluginHostEvent } from './pluginViewEvents'
import { stateChanged, type coalesceRefresh } from './stateRefresh'
import { finishedTaskTTL, mergeTasks, pruneFinishedTasks, summarizeTasks, upsertTask } from './tasks'
import { refreshSubscribedVMStats } from './vmStats'
import type { Locale, Task, VMListItem } from '../types'
import { errorToast, type ToastInput } from '../ui/toast'
import { api, events, type ConfirmPrompt, type ConfirmResolvedEvent, type ElevationPrompt } from '../wails'

const errText = (e: unknown) => parseAppError(e).summary

export function useHostStreams(opts: {
  locale: Locale
  vmLogMode: VMLogMode
  selectedVM: VMListItem | undefined
  refresh: ReturnType<typeof coalesceRefresh<unknown>>
  bumpThemeRevision: () => void
  pushToast: (toast: ToastInput) => void
  onHostDropAck: (ack: { status: string; error?: string }) => void
}) {
  const { locale, vmLogMode, selectedVM, refresh, bumpThemeRevision, pushToast, onHostDropAck } = opts
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)

  const [logsOpen, setLogsOpen] = useState(false)
  const [logResetRequest, setLogResetRequest] = useState(0)
  const [preferredTab, setLogTab] = useState<LogTab>('app')
  const logTab: LogTab = vmLogMode === 'app' || preferredTab === 'app' ? 'app'
    : vmLogMode === 'driver' ? 'qemu' : preferredTab
  const [logLines, setLogLines] = useState<LogLine[]>([])
  const [log, setLog] = useState<{ key: string; text: string }>()
  const logSeq = useRef(0)
  const [unseenErrors, setUnseenErrors] = useState(0)
  const [logBuffer] = useState(() => new LogBuffer(setLogLines, setUnseenErrors))
  const logsOpenRef = useRef(false)

  const [taskMap, setTaskMap] = useState<Record<string, Task>>({})
  const onTaskRef = useRef<(task: Task) => void>(() => {})
  const onHostDropAckRef = useRef(onHostDropAck)
  onHostDropAckRef.current = onHostDropAck
  const notifiedTasks = useRef(new Map<string, number>())

  const [closeDownloadsOpen, setCloseDownloadsOpen] = useState(false)
  const [elevationQueue, setElevationQueue] = useState<ElevationPrompt[]>([])
  const [confirmQueue, setConfirmQueue] = useState<ConfirmPrompt[]>([])
  const activeConfirmIDsRef = useRef(new Set<string>())

  const openLogs = useCallback((tab: LogTab = 'app') => {
    setLogTab(tab)
    logsOpenRef.current = true
    logBuffer.setOpen(true)
    setLogsOpen(true)
  }, [logBuffer])

  const toggleLogs = useCallback(() => {
    logsOpenRef.current = !logsOpenRef.current
    logBuffer.setOpen(logsOpenRef.current)
    setLogsOpen(logsOpenRef.current)
  }, [logBuffer])

  const clearLogs = useCallback(() => logBuffer.clear(), [logBuffer])

  const fail = useCallback((title: string, e: unknown) => {
    const toast = errorToast(locale, title, e)
    pushToast({
      ...toast,
      title: toast.errorCode === 'E_RUNTIME_ACTIVATION' ? t(locale, 'runtimeActivationFailed') : title,
      action: {
        label: t(locale, 'viewLogs'),
        onClick: () => {
          setLogResetRequest((r) => r + 1)
          openLogs('app')
        },
      },
    })
  }, [locale, pushToast, openLogs])

  useEffect(() => {
    void refresh.start()
    events.emitUIPong()
    const offPing = events.onUIPing(() => { events.emitUIPong() })
    const offState = events.onStateChanged((payload) =>
      stateChanged(payload, refresh, refreshSubscribedVMStats, bumpThemeRevision))
    const offLog = events.onLog((entry) => {
      if (!entry || typeof entry !== 'object') return
      logBuffer.push(entry)
    })
    api.GetTasks().then((list) => {
      setTaskMap((prev) => mergeTasks(prev, list ?? []))
    }).catch((e) => console.warn('[app] GetTasks failed:', e))
    const offTask = events.onTask((task) => onTaskRef.current(task))
    const onVisibility = () => {
      document.documentElement.dataset.inactive = String(document.hidden)
      if (!document.hidden) { events.emitUIPong(); void refresh() }
    }
    const onBlur = () => { document.documentElement.dataset.inactive = 'true' }
    const onFocus = () => { document.documentElement.dataset.inactive = 'false' }
    document.addEventListener('visibilitychange', onVisibility)
    window.addEventListener('blur', onBlur)
    window.addEventListener('focus', onFocus)
    const hostTimer = window.setInterval(() => {
      if (!document.hidden) void refresh.poll()
      const cutoff = Date.now() - finishedTaskTTL
      setTaskMap((prev) => pruneFinishedTasks(prev, cutoff))
      for (const [id, updatedAt] of notifiedTasks.current) {
        if (updatedAt < cutoff) notifiedTasks.current.delete(id)
      }
    }, 10000)
    return () => {
      refresh.cancel()
      offPing(); offState(); offLog(); offTask()
      logBuffer.cancel()
      document.removeEventListener('visibilitychange', onVisibility)
      window.removeEventListener('blur', onBlur)
      window.removeEventListener('focus', onFocus)
      window.clearInterval(hostTimer)
    }
  }, [refresh, bumpThemeRevision, logBuffer])

  useEffect(() => events.onRuntimeWarning((message) => {
    const { summary, code, rawDetail } = parseAppError(message)
    pushToast({
      kind: 'warning',
      title: summary,
      errorCode: code,
      rawDetail,
      detailsLabel: t(locale, 'errRawDetailsToggle'),
      copyDetailsLabel: t(locale, 'errCopyDetails'),
    })
  }), [locale, pushToast])

  useEffect(() => events.onHostDrop(({ delivered, mode }) => {
    if (mode !== 'l1_share' || delivered.length === 0) return
    const title = delivered.length === 1
      ? t(locale, 'toastFileDelivered', { name: delivered[0] })
      : t(locale, 'toastFilesDelivered', { n: delivered.length })
    pushToast({ kind: 'ok', title })
  }), [locale, pushToast])

  useEffect(() => events.onHostDropAck((ack) => onHostDropAckRef.current(ack)), [])
  useEffect(() => events.onConfirmCloseDownloads(() => setCloseDownloadsOpen(true)), [])
  useEffect(() => {
    const offRequest = events.onElevateRequest((req) => setElevationQueue((q) => [...q, req]))
    const offResolved = events.onElevateResolved((id) => setElevationQueue((q) => (
      q.some((item) => item.id === id) ? q.filter((item) => item.id !== id) : q
    )))
    return () => { offRequest(); offResolved() }
  }, [])

  const onConfirmResolvedRef = useRef<(ev: ConfirmResolvedEvent | string) => void>(() => {})
  onConfirmResolvedRef.current = (ev) => {
    const id = typeof ev === 'string' ? ev : ev?.id
    const reason = typeof ev === 'string' ? '' : (ev?.reason ?? '')
    if (!id) return
    const wasPending = activeConfirmIDsRef.current.delete(id)
    setConfirmQueue((q) => (q.some((item) => item.id === id) ? q.filter((item) => item.id !== id) : q))
    if (wasPending && reason === 'timeout') pushToast({ kind: 'error', title: tr('confirmTimedOut') })
  }
  useEffect(() => {
    const offRequest = events.onConfirmRequest((req) => {
      activeConfirmIDsRef.current.add(req.id)
      setConfirmQueue((q) => (q.some((item) => item.id === req.id) ? q : [...q, req]))
    })
    const offResolved = events.onConfirmResolved((ev) => onConfirmResolvedRef.current(ev))
    return () => { offRequest(); offResolved() }
  }, [])

  onTaskRef.current = (task: Task) => {
    publishPluginHostEvent('task.updated', task)
    if (task.kind === 'app-update' && task.status === 'failed' && !notifiedTasks.current.has(task.id)) {
      notifiedTasks.current.set(task.id, task.updated_at)
      fail(tr('updateFailed'), task.error ?? '')
    }
    const notify = task.kind === 'installer-download' || task.kind === 'recovery-download' || task.kind === 'runtime-install'
    if (task.status !== 'running' && notify && !notifiedTasks.current.has(task.id)) {
      notifiedTasks.current.set(task.id, task.updated_at)
      const isRuntime = task.kind === 'runtime-install'
      const isRecovery = task.kind === 'recovery-download'
      if (task.status === 'done') {
        if (isRecovery) {
          pushToast({ kind: 'ok', title: tr('toastOnlineRecoveryAttached', { name: task.subject }) })
          void refresh()
        } else {
          pushToast({ kind: 'ok', title: isRuntime ? tr('toastRuntimeReady', { v: task.result || task.subject }) : tr('toastInstallerReady', { v: task.subject }) })
        }
      } else if (task.status === 'canceled') {
        const wasQueued = task.step.toLowerCase().includes('waiting for another download')
        pushToast({ kind: 'ok', title: tr(wasQueued ? 'toastQueueCanceled' : 'toastDownloadPaused') })
      } else {
        fail(tr(isRuntime ? 'failRuntime' : isRecovery ? 'failAttachInstaller' : 'failDownload'), task.error ?? '')
      }
    }
    setTaskMap((prev) => upsertTask(prev, task))
  }

  const driverID = selectedVM?.driver_id ?? ''
  const name = selectedVM?.name
  const logKey = JSON.stringify([driverID, name, logTab])
  const loadVMLog = useCallback(async () => {
    if (!name || logTab === 'app') return
    const seq = ++logSeq.current
    const text = await api.ReadVMLogs(driverID, name, logTab === 'serial').catch(errText)
    if (seq === logSeq.current) setLog({ key: logKey, text })
  }, [driverID, name, logTab, logKey])

  useEffect(() => {
    if (logsOpen) void loadVMLog()
    return () => { ++logSeq.current }
  }, [logsOpen, loadVMLog])

  const resolveElevation = (id: string, approved: boolean) => {
    setElevationQueue((q) => q.filter((item) => item.id !== id))
    api.ResolveElevationRequest(id, approved).catch((e) => console.warn('[app] ResolveElevationRequest failed:', e))
  }

  const resolveConfirm = (id: string, approved: boolean, durationMinutes: number, untilPhaseExit: boolean) => {
    activeConfirmIDsRef.current.delete(id)
    setConfirmQueue((q) => q.filter((item) => item.id !== id))
    api.ResolveConfirmRequest(id, approved, durationMinutes, untilPhaseExit).catch((e) => fail(tr('confirmTimedOut'), e))
  }

  const summary = useMemo(() => summarizeTasks(taskMap), [taskMap])

  return {
    logsOpen,
    logResetRequest,
    logTab,
    setLogTab,
    logLines,
    vmLog: log?.key === logKey ? log.text : '',
    unseenErrors,
    openLogs,
    toggleLogs,
    clearLogs,
    loadVMLog,
    taskMap,
    tasks: summary.tasks,
    updates: summary.updates,
    creates: summary.creates,
    downloading: summary.downloading,
    activeTask: summary.task,
    runningTasks: summary.running,
    runtimeTask: summary.runtimeTask,
    closeDownloadsOpen,
    setCloseDownloadsOpen,
    elevationQueue,
    resolveElevation,
    confirmQueue,
    resolveConfirm,
    fail,
  }
}
