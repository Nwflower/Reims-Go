import { AlertTriangle, CheckCircle2, ChevronRight, CircleAlert, FlaskConical, FolderOpen, HardDrive, Info, LoaderCircle, Play, RefreshCw, ShieldCheck } from 'lucide-react'
import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { I18nKey, parseAppError, t } from '../i18n'
import {
  MEMORY_MARKS,
  findGPU,
  formatMemory,
  gpuCompatHint,
  gpuOptionValue,
  memorySafeLimitGB,
  recommendedCPUs,
  recommendedDisplayPresets,
  recommendedMemoryGB,
  recommendedResolution,
  shortGPUName,
} from '../lib/format'
import {
  GoldenGateBuildResult,
  GoldenGateIPSWInfo,
  GoldenGateStatus,
  HostReport,
  Locale,
  Task,
} from '../types'
import { Button } from '../ui/controls'
import { Modal } from '../ui/dialog'
import { NumberField, PopupSelect, RangeField, Segmented, SetGroup, SetRow, SetValue, Switch } from '../ui/settings'
import { api } from '../wails'

type Mode = 'build' | 'import'

interface Props {
  driverID: string
  locale: Locale
  host: HostReport
  tasks?: Task[]
  onClose: () => void
  onCompleted?: (result: GoldenGateBuildResult) => void
}

const VM_NAME_RE = /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/
const WINDOWS_RESERVED_NAME_RE = /^(?:CON|PRN|AUX|NUL|COM[1-9]|LPT[1-9])(?:\.|$)/i
const SSH_USER_RE = /^[A-Za-z0-9._-]+$/

interface ActiveSubmission {
  kind: 'vm-build-goldengate' | 'vm-import-goldengate'
  targetName: string
  knownTaskIds: Set<string>
  submittedAtMs: number
}

function isValidVMName(name: string): boolean {
  const trimmed = name.trim()
  return VM_NAME_RE.test(trimmed) && !trimmed.endsWith('.') && !WINDOWS_RESERVED_NAME_RE.test(trimmed)
}

function isCanceledAppError(err: unknown, taskCanceled: boolean): boolean {
  if (taskCanceled) return true
  const parsed = parseAppError(err)
  const combined = [parsed.summary, parsed.rawDetail ?? ''].join('\n')
  return /\bcontext canceled\b/i.test(combined)
}

export const GoldenGateBuildDialog: React.FC<Props> = ({ driverID, locale, host, tasks = [], onClose, onCompleted }) => {
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  const mountedRef = useRef(true)
  useEffect(() => {
    mountedRef.current = true
    return () => { mountedRef.current = false }
  }, [])

  const [mode, setMode] = useState<Mode>('build')
  const [status, setStatus] = useState<GoldenGateStatus | null>(null)
  const [statusLoading, setStatusLoading] = useState(true)
  const [statusError, setStatusError] = useState('')

  // Shared VM configuration
  const [name, setName] = useState('macos-goldengate')
  const [targetDir, setTargetDir] = useState('')
  const [cpus, setCpus] = useState(() => recommendedCPUs(host))
  const [memGB, setMemGB] = useState(() => recommendedMemoryGB(host))
  const [resolution, setResolution] = useState(() => recommendedResolution(host))
  const [gpu, setGpu] = useState('auto')
  const [startAfter, setStartAfter] = useState(false)

  // Tab 1: Build from IPSW
  const [donorVM, setDonorVM] = useState('')
  const [sshUser, setSshUser] = useState('')
  const [downloadIPSW, setDownloadIPSW] = useState(false)
  const [ipswPath, setIpswPath] = useState('')
  const [ipswInspecting, setIpswInspecting] = useState(false)
  const [ipswInfo, setIpswInfo] = useState<GoldenGateIPSWInfo | null>(null)
  const [ipswError, setIpswError] = useState('')
  const [kdkPath, setKdkPath] = useState('')
  const [releaseManifestPath, setReleaseManifestPath] = useState('')
  const [releaseSignaturePath, setReleaseSignaturePath] = useState('')
  const [allowUnsignedRelease, setAllowUnsignedRelease] = useState(false)
  const [workDir, setWorkDir] = useState('')
  const [diskSizeGB, setDiskSizeGB] = useState(80)
  const [buildInjectGPU, setBuildInjectGPU] = useState(true)

  const ipswReqSeqRef = useRef(0)
  const ipswPathRef = useRef(ipswPath)
  ipswPathRef.current = ipswPath

  // Tab 2: Import built disk
  const [importDiskPath, setImportDiskPath] = useState('')
  const [openCorePath, setOpenCorePath] = useState('')
  const [efiDir, setEfiDir] = useState('')
  const [importInjectGPU, setImportInjectGPU] = useState(false)
  const [importTouched, setImportTouched] = useState(false)

  // Submission state
  const [submitting, setSubmitting] = useState(false)
  const [submission, setSubmission] = useState<ActiveSubmission | null>(null)
  const [lockedTaskId, setLockedTaskId] = useState<string | null>(null)
  const lockedTaskIdRef = useRef<string | null>(null)
  const tasksRef = useRef(tasks)
  tasksRef.current = tasks
  const [canceling, setCanceling] = useState(false)
  const [submitCanceled, setSubmitCanceled] = useState<{ name: string } | null>(null)
  const [submitError, setSubmitError] = useState<{ summary: string; rawDetail?: string } | null>(null)
  const [result, setResult] = useState<GoldenGateBuildResult | null>(null)
  const [startingVM, setStartingVM] = useState(false)
  const [startedVM, setStartedVM] = useState(false)
  const [startRetryError, setStartRetryError] = useState<{ summary: string; rawDetail?: string } | null>(null)

  const loadStatus = useCallback(async () => {
    setStatusLoading(true)
    setStatusError('')
    try {
      const st = await api.goldenGateStatus()
      if (!mountedRef.current) return
      setStatus(st)
      const donors = st.stoppedDonorVMs ?? []
      setDonorVM((prev) => (prev && donors.includes(prev) ? prev : (donors[0] ?? '')))
      if (st.minTargetDiskGiB > 0) {
        setDiskSizeGB((prev) => Math.max(prev, st.minTargetDiskGiB))
      }
      if (!st.prebuiltKextsReady) {
        setBuildInjectGPU(false)
        setImportInjectGPU(false)
      }
    } catch (e) {
      if (!mountedRef.current) return
      setStatusError(parseAppError(e).summary)
    } finally {
      if (mountedRef.current) setStatusLoading(false)
    }
  }, [])

  useEffect(() => {
    void loadStatus()
  }, [loadStatus])

  const donors = status?.stoppedDonorVMs ?? []
  const minDiskGiB = status?.minTargetDiskGiB && status.minTargetDiskGiB > 0 ? status.minTargetDiskGiB : 80
  const minFreeGiB = status?.minBuildFreeGiB && status.minBuildFreeGiB > 0 ? status.minBuildFreeGiB : 120
  const macOSVersion = status?.macOSVersion || '27.2.1'
  const targetBuild = status?.build || '26B131'
  const donorBuild = status?.donorBuild || '25G342'
  const kextsReady = !!status?.prebuiltKextsReady
  const supported = !!status?.supported && !statusError
  const showEmptyDonorNotice = status !== null && !statusLoading && !statusError && status.supported && donors.length === 0

  const threads = Math.max(host.logical_cpus || 0, 1)
  const cpuRec = recommendedCPUs(host)
  const memRec = recommendedMemoryGB(host)
  const memSafe = memorySafeLimitGB(host)
  const memMax = Math.max(Math.floor((host.total_ram_gb || 16) * 0.85), memRec, 4)
  const realGPUs = useMemo(() => (host.gpus ?? []).filter((g) => g.kind !== 'virtual'), [host.gpus])
  const selectedGPU = findGPU(host, gpu)
  const selectedGPUHint = gpuCompatHint(locale, selectedGPU)

  const activeTask = useMemo(() => {
    if (!submitting || !submission) return null
    if (lockedTaskId) {
      return tasks.find((tk) => tk.id === lockedTaskId && tk.status === 'running') ?? null
    }
    const candidates = tasks.filter(
      (tk) =>
        tk.status === 'running'
        && tk.kind === submission.kind
        && tk.subject === submission.targetName
        && !submission.knownTaskIds.has(tk.id)
        && tk.started_at >= submission.submittedAtMs,
    )
    if (candidates.length === 0) return null
    return candidates.reduce((latest, tk) => (tk.started_at >= latest.started_at ? tk : latest))
  }, [submitting, submission, lockedTaskId, tasks])

  useEffect(() => {
    if (submitting && !lockedTaskId && activeTask?.id) {
      lockedTaskIdRef.current = activeTask.id
      setLockedTaskId(activeTask.id)
    }
  }, [submitting, lockedTaskId, activeTask])

  const trimmedName = name.trim()
  const nameError = !trimmedName || !VM_NAME_RE.test(trimmedName) || trimmedName.endsWith('.')
    ? tr('ggFieldNameInvalid')
    : !isValidVMName(trimmedName)
      ? tr('ggFieldNameReserved')
      : mode === 'build' && donorVM && trimmedName.toLowerCase() === donorVM.toLowerCase()
        ? tr('ggFieldNameSameAsDonor')
        : ''

  const trimmedSSHUser = sshUser.trim()
  const sshUserError = mode === 'build' && trimmedSSHUser && !SSH_USER_RE.test(trimmedSSHUser)
    ? tr('ggFieldSSHUserInvalid')
    : ''

  const trimmedReleaseManifest = releaseManifestPath.trim()
  const trimmedReleaseSignature = releaseSignaturePath.trim()
  const releaseSigError = mode === 'build' && trimmedReleaseManifest && !allowUnsignedRelease && !trimmedReleaseSignature
    ? tr('ggFieldReleaseSignatureRequired')
    : ''

  const diskSizeError = mode === 'build' && diskSizeGB < minDiskGiB
    ? tr('ggFieldDiskSizeInvalid', { min: minDiskGiB })
    : ''

  const buildCanSubmit = supported && !statusLoading && !submitting && !nameError && !diskSizeError
    && !sshUserError && !releaseSigError && !!donorVM
    && (downloadIPSW || ipswInfo === null || ipswInfo.supported)
    && (!buildInjectGPU || kextsReady)

  const importHasBoot = Boolean(openCorePath.trim() || efiDir.trim())
  const importCanSubmit = supported && !statusLoading && !submitting && !nameError
    && Boolean(importDiskPath.trim()) && importHasBoot
    && (!importInjectGPU || (Boolean(efiDir.trim()) && kextsReady))

  const canSubmit = mode === 'build' ? buildCanSubmit : importCanSubmit

  const invalidateIpswInspection = useCallback(() => {
    ipswReqSeqRef.current += 1
    setIpswInspecting(false)
    setIpswInfo(null)
    setIpswError('')
  }, [])

  const updateIpswPath = useCallback((next: string) => {
    ipswPathRef.current = next
    setIpswPath(next)
    invalidateIpswInspection()
  }, [invalidateIpswInspection])

  const handleInspectIPSW = async () => {
    const targetPath = ipswPathRef.current.trim()
    const reqSeq = ++ipswReqSeqRef.current
    setIpswInspecting(true)
    setIpswError('')
    setIpswInfo(null)
    try {
      const info = await api.inspectGoldenGateIPSW(targetPath)
      if (!mountedRef.current || ipswReqSeqRef.current !== reqSeq || ipswPathRef.current.trim() !== targetPath) {
        return
      }
      setIpswInfo(info)
    } catch (e) {
      if (!mountedRef.current || ipswReqSeqRef.current !== reqSeq || ipswPathRef.current.trim() !== targetPath) {
        return
      }
      setIpswError(parseAppError(e).summary)
    } finally {
      if (mountedRef.current && ipswReqSeqRef.current === reqSeq) {
        setIpswInspecting(false)
      }
    }
  }

  const pickFile = async (titleKey: I18nKey, pattern: string, setter: (v: string) => void) => {
    const picked = await api.PickFile(tr(titleKey), pattern)
    if (picked) setter(picked)
  }

  const pickDirectory = async (titleKey: I18nKey, setter: (v: string) => void) => {
    const picked = await api.PickDirectory(tr(titleKey))
    if (picked) setter(picked)
  }

  const handleCancelTask = async () => {
    if (!activeTask?.id || !activeTask.cancelable || canceling) return
    setCanceling(true)
    try {
      await api.CancelTask(activeTask.id)
    } catch {
      if (mountedRef.current) setCanceling(false)
    }
  }

  const activeStartError = useMemo(() => {
    if (!result || startedVM) return null
    if (startRetryError) return startRetryError
    if (!result.startError) return null
    const parsed = parseAppError(result.startError)
    return { summary: parsed.summary || result.startError, rawDetail: parsed.rawDetail }
  }, [result, startedVM, startRetryError])

  const handleStartCreatedVM = async () => {
    if (!result || startingVM) return
    setStartingVM(true)
    try {
      await api.StartVMWithDriver(driverID, result.name)
      if (!mountedRef.current) return
      setStartRetryError(null)
      setStartedVM(true)
    } catch (e) {
      if (!mountedRef.current) return
      const parsed = parseAppError(e)
      setStartRetryError({ summary: parsed.summary, rawDetail: parsed.rawDetail })
    } finally {
      if (mountedRef.current) setStartingVM(false)
    }
  }

  const handleSubmit = async () => {
    if (!canSubmit) return
    const submitKind: ActiveSubmission['kind'] = mode === 'build' ? 'vm-build-goldengate' : 'vm-import-goldengate'
    const submitName = trimmedName
    const knownTaskIds = new Set(tasksRef.current.map((tk) => tk.id))
    const submittedAtMs = Date.now()
    lockedTaskIdRef.current = null
    setLockedTaskId(null)
    setSubmission({ kind: submitKind, targetName: submitName, knownTaskIds, submittedAtMs })
    setSubmitting(true)
    setCanceling(false)
    setSubmitCanceled(null)
    setSubmitError(null)
    setResult(null)
    setStartedVM(false)
    setStartRetryError(null)
    try {
      let res: GoldenGateBuildResult
      if (mode === 'build') {
        const useReleaseManifest = Boolean(trimmedReleaseManifest)
        res = await api.buildGoldenGateVM({
          sshUser: trimmedSSHUser || undefined,
          releaseManifestPath: useReleaseManifest ? trimmedReleaseManifest : undefined,
          releaseSignaturePath: useReleaseManifest && !allowUnsignedRelease && trimmedReleaseSignature
            ? trimmedReleaseSignature
            : undefined,
          allowUnsignedRelease: useReleaseManifest && allowUnsignedRelease ? true : undefined,
          name: submitName,
          dir: targetDir.trim(),
          donorVM,
          ipswPath: downloadIPSW ? '' : ipswPath.trim(),
          downloadIPSW,
          kdkPath: kdkPath.trim(),
          diskSize: `${diskSizeGB}G`,
          cpus,
          memory: `${memGB}G`,
          resolution,
          gpu,
          injectReimsGPU: buildInjectGPU && kextsReady,
          workDir: workDir.trim(),
          start: startAfter,
        })
      } else {
        res = await api.importGoldenGateVM({
          name: submitName,
          dir: targetDir.trim(),
          diskPath: importDiskPath.trim(),
          openCorePath: openCorePath.trim(),
          efiDir: efiDir.trim(),
          cpus,
          memory: `${memGB}G`,
          resolution,
          gpu,
          injectReimsGPU: importInjectGPU && Boolean(efiDir.trim()) && kextsReady,
          sourceIPSW: '',
          donorVM: '',
          start: startAfter,
        })
      }
      if (!mountedRef.current) return
      setResult(res)
    } catch (e) {
      if (!mountedRef.current) return
      const taskId = lockedTaskIdRef.current
      const matchedTask = taskId
        ? tasksRef.current.find((tk) => tk.id === taskId)
        : tasksRef.current.find(
            (tk) => tk.kind === submitKind && tk.subject === submitName && !knownTaskIds.has(tk.id),
          )
      if (isCanceledAppError(e, matchedTask?.status === 'canceled')) {
        setSubmitCanceled({ name: submitName })
      } else {
        const parsed = parseAppError(e)
        setSubmitError({ summary: parsed.summary, rawDetail: parsed.rawDetail })
      }
    } finally {
      if (mountedRef.current) {
        setSubmitting(false)
        setCanceling(false)
        setSubmission(null)
        lockedTaskIdRef.current = null
        setLockedTaskId(null)
      }
    }
  }

  const diskPresets = Array.from(new Set([minDiskGiB, 128, 256]))

  return (
    <Modal
      className="wizard-dialog"
      title={tr('ggDialogTitle')}
      subtitle={tr('ggDialogSubtitle', { version: macOSVersion, build: targetBuild })}
      closeLabel={tr('close')}
      dismissable={!submitting && !startingVM}
      onClose={onClose}
    >
      <div className="dialog-body">
        <div className="notice notice-warn" role="status">
          <div className="notice-main">
            <FlaskConical size={16} className="notice-icon" aria-hidden="true" />
            <div className="notice-text">
              <div className="notice-title">{tr('ggRiskTitle')}</div>
              <div className="notice-sub">{tr('ggRiskBody')}</div>
            </div>
          </div>
        </div>

        {statusLoading ? (
          <div className="notice notice-info" role="status">
            <div className="notice-main">
              <LoaderCircle size={15} className="notice-icon spin" aria-hidden="true" />
              <div className="notice-text">
                <div className="notice-title">{tr('ggStatusLoading')}</div>
              </div>
            </div>
          </div>
        ) : statusError ? (
          <div className="notice notice-error" role="alert">
            <div className="notice-main">
              <CircleAlert size={16} className="notice-icon" aria-hidden="true" />
              <div className="notice-text">
                <div className="notice-title">{tr('ggStatusLoadFailed')}</div>
                <div className="notice-sub">{statusError}</div>
              </div>
            </div>
            <Button onClick={() => void loadStatus()} icon={<RefreshCw size={13} />}>
              {tr('ggStatusRetry')}
            </Button>
          </div>
        ) : status && (
          <>
            {!status.supported && (
              <div className="notice notice-error" role="alert">
                <div className="notice-main">
                  <AlertTriangle size={16} className="notice-icon" aria-hidden="true" />
                  <div className="notice-text">
                    <div className="notice-title">{tr('ggUnavailableTitle')}</div>
                    {status.reason && <div className="notice-sub">{status.reason}</div>}
                  </div>
                </div>
                <Button onClick={() => void loadStatus()} icon={<RefreshCw size={13} />}>
                  {tr('refresh')}
                </Button>
              </div>
            )}

            <SetGroup title={tr('ggStatusGroup')}>
              <SetValue
                title={tr('ggStatusRuntime')}
                value={status.supported
                  ? (
                    <span className="badge badge-ok">
                      {status.runtimeCommit
                        ? tr('ggStatusRuntimeReady', { commit: status.runtimeCommit })
                        : tr('ggStatusRuntimeReadyShort')}
                    </span>
                  )
                  : <span className="badge badge-danger">{tr('ggStatusRuntimeUnavailable')}</span>}
              />
              <SetValue
                title={tr('ggStatusKexts')}
                value={status.prebuiltKextsReady
                  ? (
                    <span className="badge badge-ok" title={status.prebuiltKextsDir}>
                      {tr('ggStatusKextsReady')}
                    </span>
                  )
                  : <span className="badge badge-warn">{tr('ggStatusKextsMissing')}</span>}
              />
              <SetValue
                title={tr('ggStatusDonors')}
                value={!status.supported
                  ? <span className="muted">—</span>
                  : donors.length > 0
                    ? (
                      <span className="hstack" style={{ justifyContent: 'flex-end', flexWrap: 'wrap' }}>
                        <span className="badge badge-accent">{tr('ggStatusDonorsCount', { n: donors.length })}</span>
                        <span className="mono" style={{ fontSize: 'var(--fs-12)' }}>{donors.join(', ')}</span>
                      </span>
                    )
                    : <span className="badge badge-warn">{tr('ggStatusDonorsNone')}</span>}
              />
              <SetValue
                title={tr('ggStatusTargetSpec')}
                value={tr('ggStatusTargetSpecValue', {
                  version: macOSVersion,
                  build: targetBuild,
                  donorBuild,
                  minDisk: minDiskGiB,
                  minFree: minFreeGiB,
                })}
              />
            </SetGroup>
          </>
        )}

        <Segmented
          wide
          label={tr('ggTabLabel')}
          value={mode}
          onChange={(next) => {
            if (submitting || startingVM) return
            setMode(next)
            setSubmitCanceled(null)
            setSubmitError(null)
            setResult(null)
            setStartedVM(false)
            setStartRetryError(null)
          }}
          options={[
            { value: 'build' as const, label: tr('ggTabBuild') },
            { value: 'import' as const, label: tr('ggTabImport') },
          ]}
        />

        {submitting && (
          <div className="notice notice-info" role="status">
            <div className="notice-main">
              <LoaderCircle size={16} className="notice-icon spin" aria-hidden="true" />
              <div className="notice-text">
                <div className="notice-title">
                  {tr(mode === 'build' ? 'ggRunningBuild' : 'ggRunningImport', { name: submission?.targetName ?? trimmedName })}
                </div>
                {activeTask && (
                  <div className="notice-sub">
                    {[activeTask.step, activeTask.percent > 0 ? `${Math.round(activeTask.percent)}%` : ''].filter(Boolean).join(' · ')}
                  </div>
                )}
              </div>
            </div>
            {activeTask?.id && activeTask.cancelable && (
              <Button variant="ghost" busy={canceling} disabled={canceling} onClick={() => void handleCancelTask()}>
                {canceling ? tr('ggCancelingTask') : tr('ggCancelTask')}
              </Button>
            )}
          </div>
        )}

        {submitCanceled && !submitting && (
          <div className="notice notice-info" role="status">
            <div className="notice-main">
              <Info size={16} className="notice-icon" aria-hidden="true" />
              <div className="notice-text">
                <div className="notice-title">{tr('ggCanceledTitle', { name: submitCanceled.name })}</div>
                <div className="notice-sub">{tr('ggCanceledDesc')}</div>
              </div>
            </div>
          </div>
        )}

        {submitError && (
          <div className="notice notice-error" role="alert">
            <div className="notice-main">
              <CircleAlert size={16} className="notice-icon" aria-hidden="true" />
              <div className="notice-text">
                <div className="notice-title">{submitError.summary}</div>
                {submitError.rawDetail && (
                  <details style={{ marginTop: 'var(--sp-1)' }}>
                    <summary style={{ cursor: 'pointer', fontSize: 'var(--fs-12)' }}>{tr('errRawDetailsToggle')}</summary>
                    <pre className="mono" style={{ margin: 'var(--sp-1) 0 0', whiteSpace: 'pre-wrap', wordBreak: 'break-all', fontSize: 'var(--fs-11)' }}>
                      {submitError.rawDetail}
                    </pre>
                  </details>
                )}
              </div>
            </div>
          </div>
        )}

        {result && (
          <div className="stack-2">
            <div className="notice notice-ok" role="status" style={{ width: '100%' }}>
              <div className="notice-main">
                <CheckCircle2 size={16} className="notice-icon" aria-hidden="true" />
                <div className="notice-text">
                  <div className="notice-title">{tr('ggSuccessTitle', { name: result.name })}</div>
                  <div className="notice-sub mono">
                    {tr('ggSuccessDir')}: {result.dir}
                  </div>
                  {result.diskPath && (
                    <div className="notice-sub mono">
                      {tr('ggSuccessDisk')}: {result.diskPath}
                    </div>
                  )}
                  {result.openCorePath && (
                    <div className="notice-sub mono">
                      {tr('ggSuccessOpenCore')}: {result.openCorePath}
                    </div>
                  )}
                  {startedVM && (
                    <div className="notice-sub">{tr('ggStartVMSucceeded', { name: result.name })}</div>
                  )}
                </div>
              </div>
            </div>
            {activeStartError && (
              <div className="notice notice-warn" role="alert" style={{ width: '100%' }}>
                <div className="notice-main">
                  <AlertTriangle size={16} className="notice-icon" aria-hidden="true" />
                  <div className="notice-text">
                    <div className="notice-title">{tr('ggStartFailedTitle')}</div>
                    <div className="notice-sub">{activeStartError.summary}</div>
                    {activeStartError.rawDetail && (
                      <details style={{ marginTop: 'var(--sp-1)' }}>
                        <summary style={{ cursor: 'pointer', fontSize: 'var(--fs-12)' }}>{tr('errRawDetailsToggle')}</summary>
                        <pre className="mono" style={{ margin: 'var(--sp-1) 0 0', whiteSpace: 'pre-wrap', wordBreak: 'break-all', fontSize: 'var(--fs-11)' }}>
                          {activeStartError.rawDetail}
                        </pre>
                      </details>
                    )}
                  </div>
                </div>
                <Button
                  variant="primary"
                  busy={startingVM}
                  disabled={startingVM}
                  icon={<Play size={13} />}
                  onClick={() => void handleStartCreatedVM()}
                >
                  {startingVM ? tr('ggStartingVM') : tr('ggStartVM')}
                </Button>
              </div>
            )}
          </div>
        )}

        <SetGroup title={tr('ggSectionBasics')}>
          <SetRow
            title={tr('ggFieldName')}
            desc={tr('ggFieldNameHint')}
            error={nameError}
            disabled={submitting}
            control={
              <input
                className="input name-input"
                aria-label={tr('ggFieldName')}
                value={name}
                onChange={(e) => setName(e.target.value)}
                spellCheck={false}
              />
            }
          />
          <SetRow
            title={tr('ggFieldTargetDir')}
            desc={targetDir
              ? <span className="mono path-text" title={targetDir}>{targetDir}</span>
              : tr('ggFieldTargetDirDefault')}
            disabled={submitting}
            control={
              <div className="hstack">
                {targetDir && (
                  <Button variant="ghost" onClick={() => setTargetDir('')}>
                    {tr('ggUseDefault')}
                  </Button>
                )}
                <Button icon={<FolderOpen size={13} />} onClick={() => void pickDirectory('ggPickTargetDirTitle', setTargetDir)}>
                  {tr('ggChooseFolder')}
                </Button>
              </div>
            }
          />
        </SetGroup>

        {mode === 'build' ? (
          <>
            <SetGroup title={tr('ggSectionInputs')}>
              {showEmptyDonorNotice ? (
                <div style={{ padding: '12px 16px' }}>
                  <div className="notice notice-warn" role="status">
                    <div className="notice-main">
                      <AlertTriangle size={15} className="notice-icon" aria-hidden="true" />
                      <div className="notice-text">
                        <div className="notice-title">{tr('ggDonorEmptyTitle')}</div>
                        <div className="notice-sub">{tr('ggDonorEmptyDesc')}</div>
                      </div>
                    </div>
                    <Button disabled={statusLoading || submitting} onClick={() => void loadStatus()} icon={<RefreshCw size={13} />}>
                      {tr('refresh')}
                    </Button>
                  </div>
                </div>
              ) : donors.length > 0 ? (
                <SetRow
                  title={tr('ggFieldDonor')}
                  desc={tr('ggFieldDonorDesc', { donorBuild })}
                  disabled={submitting || statusLoading}
                  control={
                    <PopupSelect
                      id="gg-donor-vm"
                      label={tr('ggFieldDonor')}
                      placeholder={tr('ggFieldDonorPlaceholder')}
                      value={donorVM}
                      onChange={setDonorVM}
                      options={donors.map((vm) => ({ value: vm, label: vm }))}
                    />
                  }
                />
              ) : null}

              <SetRow
                title={tr('ggFieldSSHUser')}
                desc={tr('ggFieldSSHUserDesc')}
                error={sshUserError}
                disabled={submitting}
                control={
                  <input
                    className="input name-input"
                    aria-label={tr('ggFieldSSHUser')}
                    placeholder={tr('sshUserPlaceholder')}
                    value={sshUser}
                    onChange={(e) => setSshUser(e.target.value)}
                    spellCheck={false}
                  />
                }
              />

              <SetRow
                title={tr('ggFieldDownloadIPSW')}
                desc={tr('ggFieldDownloadIPSWDesc')}
                disabled={submitting}
                control={
                  <Switch
                    label={tr('ggFieldDownloadIPSW')}
                    checked={downloadIPSW}
                    onChange={(checked) => {
                      setDownloadIPSW(checked)
                      invalidateIpswInspection()
                    }}
                  />
                }
              />

              {!downloadIPSW && (
                <SetRow
                  title={tr('ggFieldIPSW')}
                  desc={tr('ggFieldIPSWDesc')}
                  disabled={submitting}
                  block={
                    <div className="stack-1">
                      <div className="hstack" style={{ width: '100%' }}>
                        <input
                          className="input mono"
                          style={{ flex: 1, minWidth: 0 }}
                          aria-label={tr('ggFieldIPSW')}
                          placeholder={tr('ggFieldIPSWPlaceholder')}
                          value={ipswPath}
                          onChange={(e) => updateIpswPath(e.target.value)}
                          spellCheck={false}
                        />
                        <Button onClick={() => void pickFile('ggPickIPSWTitle', '*.ipsw', updateIpswPath)}>
                          {tr('ggChooseFile')}
                        </Button>
                        <Button
                          busy={ipswInspecting}
                          icon={<ShieldCheck size={13} />}
                          onClick={() => void handleInspectIPSW()}
                        >
                          {ipswInspecting ? tr('ggInspectingIPSW') : tr('ggInspectIPSW')}
                        </Button>
                      </div>
                      {ipswInfo && (
                        <div className={`notice ${ipswInfo.supported ? 'notice-ok' : 'notice-error'}`} role="status">
                          <div className="notice-main">
                            {ipswInfo.supported
                              ? <CheckCircle2 size={15} className="notice-icon" aria-hidden="true" />
                              : <CircleAlert size={15} className="notice-icon" aria-hidden="true" />}
                            <div className="notice-text">
                              <div className="notice-title">
                                {ipswInfo.supported
                                  ? tr('ggIPSWValid', {
                                      version: ipswInfo.productVersion,
                                      build: ipswInfo.productBuild,
                                      size: (ipswInfo.sizeBytes / 1e9).toFixed(2),
                                    })
                                  : tr('ggIPSWInvalid', {
                                      version: ipswInfo.productVersion,
                                      build: ipswInfo.productBuild,
                                      reason: ipswInfo.reason || '',
                                    })}
                              </div>
                              {ipswInfo.path && (
                                <div className="notice-sub mono">{ipswInfo.path}</div>
                              )}
                            </div>
                          </div>
                        </div>
                      )}
                      {ipswError && (
                        <div className="notice notice-error" role="alert">
                          <div className="notice-main">
                            <CircleAlert size={15} className="notice-icon" aria-hidden="true" />
                            <div className="notice-text">
                              <div className="notice-title">{tr('ggIPSWError', { err: ipswError })}</div>
                            </div>
                          </div>
                        </div>
                      )}
                    </div>
                  }
                />
              )}

              <SetRow
                title={tr('ggFieldKDK')}
                desc={kdkPath
                  ? <span className="mono path-text" title={kdkPath}>{kdkPath}</span>
                  : tr('ggFieldKDKDesc', { donorBuild })}
                disabled={submitting}
                control={
                  <div className="hstack">
                    {kdkPath && (
                      <Button variant="ghost" onClick={() => setKdkPath('')}>
                        {tr('ggUseDefault')}
                      </Button>
                    )}
                    <Button onClick={() => void pickFile('ggPickKDKTitle', '*.dmg', setKdkPath)}>
                      {tr('ggChooseFile')}
                    </Button>
                  </div>
                }
              />
            </SetGroup>

            <details className="tech">
              <summary>
                <ChevronRight size={14} aria-hidden="true" />
                {tr('ggSectionAdvanced')}
              </summary>
              <div className="tech-body">
                <SetGroup>
                  <SetRow
                    title={tr('ggFieldReleaseManifest')}
                    desc={releaseManifestPath
                      ? <span className="mono path-text" title={releaseManifestPath}>{releaseManifestPath}</span>
                      : tr('ggFieldReleaseManifestDesc')}
                    disabled={submitting}
                    control={
                      <div className="hstack">
                        {releaseManifestPath && (
                          <Button
                            variant="ghost"
                            onClick={() => {
                              setReleaseManifestPath('')
                              setReleaseSignaturePath('')
                              setAllowUnsignedRelease(false)
                            }}
                          >
                            {tr('clear')}
                          </Button>
                        )}
                        <Button onClick={() => void pickFile('ggPickReleaseManifestTitle', '*.json', setReleaseManifestPath)}>
                          {tr('ggChooseFile')}
                        </Button>
                      </div>
                    }
                  />
                  <SetRow
                    title={tr('ggFieldReleaseSignature')}
                    desc={releaseSignaturePath
                      ? <span className="mono path-text" title={releaseSignaturePath}>{releaseSignaturePath}</span>
                      : tr('ggFieldReleaseSignatureDesc')}
                    error={releaseSigError}
                    disabled={submitting || !trimmedReleaseManifest || allowUnsignedRelease}
                    reason={!trimmedReleaseManifest ? tr('ggFieldReleaseNeedsManifest') : undefined}
                    control={
                      <div className="hstack">
                        {releaseSignaturePath && (
                          <Button variant="ghost" onClick={() => setReleaseSignaturePath('')}>
                            {tr('clear')}
                          </Button>
                        )}
                        <Button onClick={() => void pickFile('ggPickReleaseSignatureTitle', '*.sig', setReleaseSignaturePath)}>
                          {tr('ggChooseFile')}
                        </Button>
                      </div>
                    }
                  />
                  <SetRow
                    title={tr('ggFieldAllowUnsignedRelease')}
                    desc={tr('ggFieldAllowUnsignedReleaseDesc')}
                    disabled={submitting || !trimmedReleaseManifest}
                    reason={!trimmedReleaseManifest ? tr('ggFieldReleaseNeedsManifest') : undefined}
                    control={
                      <Switch
                        label={tr('ggFieldAllowUnsignedRelease')}
                        checked={allowUnsignedRelease}
                        onChange={setAllowUnsignedRelease}
                      />
                    }
                  />
                </SetGroup>
              </div>
            </details>

            <SetGroup title={tr('ggSectionStorage')}>
              <SetRow
                title={tr('ggFieldDiskSize')}
                desc={tr('ggFieldDiskSizeHint', { min: minDiskGiB })}
                error={diskSizeError}
                disabled={submitting}
                control={
                  <div className="hstack">
                    <Segmented
                      label={tr('ggFieldDiskSize')}
                      value={diskPresets.includes(diskSizeGB) ? diskSizeGB : undefined}
                      onChange={setDiskSizeGB}
                      options={diskPresets.map((gb) => ({ value: gb, label: formatMemory(`${gb}G`, locale) }))}
                    />
                    <NumberField
                      label={tr('ggFieldDiskSize')}
                      value={diskSizeGB}
                      min={minDiskGiB}
                      max={4096}
                      unit="GB"
                      size={4}
                      onChange={setDiskSizeGB}
                    />
                  </div>
                }
              />
              <SetRow
                title={tr('ggFieldWorkDir')}
                desc={workDir
                  ? <span className="mono path-text" title={workDir}>{workDir}</span>
                  : tr('ggFieldWorkDirDefault', { minFree: minFreeGiB })}
                disabled={submitting}
                control={
                  <div className="hstack">
                    {workDir && (
                      <Button variant="ghost" onClick={() => setWorkDir('')}>
                        {tr('ggUseDefault')}
                      </Button>
                    )}
                    <Button icon={<FolderOpen size={13} />} onClick={() => void pickDirectory('ggPickWorkDirTitle', setWorkDir)}>
                      {tr('ggChooseFolder')}
                    </Button>
                  </div>
                }
              />
            </SetGroup>
          </>
        ) : (
          <SetGroup title={tr('ggSectionImportFiles')}>
            <SetRow
              title={tr('ggFieldImportDisk')}
              desc={importDiskPath
                ? <span className="mono path-text" title={importDiskPath}>{importDiskPath}</span>
                : tr('ggFieldImportDiskDesc')}
              error={importTouched && !importDiskPath.trim() ? tr('ggFieldImportDiskRequired') : undefined}
              disabled={submitting}
              control={
                <Button
                  icon={<HardDrive size={13} />}
                  onClick={() => void pickFile('ggPickDiskTitle', '*.qcow2;*.img;*.vmdk;*.raw', (p) => {
                    setImportTouched(true)
                    setImportDiskPath(p)
                  })}
                >
                  {tr('ggChooseFile')}
                </Button>
              }
            />
            <SetRow
              title={tr('ggFieldOpenCore')}
              desc={openCorePath
                ? <span className="mono path-text" title={openCorePath}>{openCorePath}</span>
                : tr('ggFieldOpenCoreDesc')}
              error={importTouched && !importHasBoot ? tr('ggFieldBootRequired') : undefined}
              disabled={submitting}
              control={
                <div className="hstack">
                  {openCorePath && (
                    <Button variant="ghost" onClick={() => { setImportTouched(true); setOpenCorePath('') }}>
                      {tr('clear')}
                    </Button>
                  )}
                  <Button onClick={() => void pickFile('ggPickOpenCoreTitle', '*.qcow2;*.img;*.raw', (p) => { setImportTouched(true); setOpenCorePath(p) })}>
                    {tr('ggChooseFile')}
                  </Button>
                </div>
              }
            />
            <SetRow
              title={tr('ggFieldEFIDir')}
              desc={efiDir
                ? <span className="mono path-text" title={efiDir}>{efiDir}</span>
                : tr('ggFieldEFIDirDesc')}
              disabled={submitting}
              control={
                <div className="hstack">
                  {efiDir && (
                    <Button
                      variant="ghost"
                      onClick={() => {
                        setImportTouched(true)
                        setEfiDir('')
                        setImportInjectGPU(false)
                      }}
                    >
                      {tr('clear')}
                    </Button>
                  )}
                  <Button icon={<FolderOpen size={13} />} onClick={() => void pickDirectory('ggPickEFITitle', (p) => { setImportTouched(true); setEfiDir(p) })}>
                    {tr('ggChooseFolder')}
                  </Button>
                </div>
              }
            />
          </SetGroup>
        )}

        <SetGroup title={tr('ggSectionHardware')}>
          <SetRow
            title={tr('ggFieldCPUs')}
            disabled={submitting}
            block={
              <RangeField
                label={tr('ggFieldCPUs')}
                value={cpus}
                min={1}
                max={threads}
                unit={tr('ggFieldCPUsUnit')}
                onChange={setCpus}
                recommend={[Math.min(4, cpuRec), cpuRec]}
                warnFrom={threads > 2 ? threads - 1 : undefined}
                marks={[1, 2, 4, 6, 8, 12, 16, 24, 32, 48, 64].concat(threads).map((n) => ({ value: n, label: String(n) }))}
              />
            }
          />
          <SetRow
            title={tr('ggFieldMemory')}
            disabled={submitting}
            block={
              <RangeField
                label={tr('ggFieldMemory')}
                value={memGB}
                min={4}
                max={memMax}
                unit="GB"
                onChange={setMemGB}
                recommend={[Math.min(4, memRec), memRec]}
                warnFrom={memSafe + 1}
                marks={MEMORY_MARKS.concat(memMax).map((n) => ({ value: n, label: String(n) }))}
              />
            }
          />
          <SetRow
            title={tr('ggFieldInjectGPU')}
            desc={tr('ggFieldInjectGPUDesc')}
            disabled={submitting || !kextsReady || (mode === 'import' && !efiDir.trim())}
            reason={!kextsReady
              ? tr('ggFieldInjectGPUNoKexts')
              : mode === 'import' && !efiDir.trim()
                ? tr('ggFieldInjectGPUNeedsEFI')
                : undefined}
            control={
              <Switch
                label={tr('ggFieldInjectGPU')}
                checked={mode === 'build' ? buildInjectGPU : importInjectGPU}
                onChange={(checked) => {
                  if (mode === 'build') setBuildInjectGPU(checked)
                  else setImportInjectGPU(checked)
                }}
              />
            }
          />
          <SetRow
            title={tr('ggFieldGPU')}
            desc={selectedGPUHint ? <span className="warn-text">{selectedGPUHint}</span> : undefined}
            disabled={submitting}
            control={
              <PopupSelect
                id="gg-gpu"
                label={tr('ggFieldGPU')}
                value={gpu}
                onChange={setGpu}
                options={[
                  { value: 'auto', label: tr('ggFieldGPUAuto'), detail: host.recommended_gpu ? shortGPUName(host.recommended_gpu.name) : undefined },
                  ...realGPUs.map((g) => ({
                    value: gpuOptionValue(g, realGPUs),
                    label: shortGPUName(g.name),
                    detail: g.vulkan_version ? `Vulkan ${g.vulkan_version}` : undefined,
                  })),
                ]}
              />
            }
          />
          <SetRow
            title={tr('resolution')}
            disabled={submitting}
            control={
              <PopupSelect
                id="gg-res"
                label={tr('resolution')}
                value={resolution}
                onChange={setResolution}
                options={recommendedDisplayPresets(host).map((p) => ({
                  value: p.resolution,
                  label: p.label,
                }))}
              />
            }
          />
          <SetRow
            title={tr('ggFieldStart')}
            disabled={submitting}
            control={
              <Switch
                label={tr('ggFieldStart')}
                checked={startAfter}
                onChange={setStartAfter}
              />
            }
          />
        </SetGroup>
      </div>

      <div className="dialog-foot">
        <Button variant="ghost" disabled={submitting || startingVM} onClick={onClose}>
          {result ? tr('close') : tr('cancel')}
        </Button>
        {result ? (
          <Button
            variant="primary"
            disabled={startingVM}
            onClick={() => {
              if (onCompleted) onCompleted(result)
              else onClose()
            }}
          >
            {tr('ggSuccessDone')}
          </Button>
        ) : (
          <Button
            variant="primary"
            busy={submitting}
            disabled={!canSubmit}
            onClick={() => void handleSubmit()}
          >
            {mode === 'build' ? tr('ggSubmitBuild') : tr('ggSubmitImport')}
          </Button>
        )}
      </div>
    </Modal>
  )
}
