import { Play } from 'lucide-react'
import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import '../i18n/domains/wizard.gen'
import '../i18n/domains/settings.gen'
import type { ParsedAppError } from '../i18n'
import { I18nKey, parseAppError, t } from '../i18n'
import {
  AutoInstallDraftFields,
  defaultAutoInstallDraft,
  getAutoInstallFieldErrors,
  requiresAppleSLAConfirmation,
  supportsAutoInstallerForSource,
  supportsOfflineProvisioningSource,
} from '../lib/autoInstallDraft'
import { AUTO_RESOLUTION_OPTION, initialWizardManualResolution, resolveEffectiveWizardOpts, selectWizardResolution, switchWizardGraphics, toggleWizardBorderless } from '../lib/displayResolution'
import { driverRunnerReady, isMacOSDriver, STAMBHA_DRIVER_ID } from '../lib/endpoints'
import { FullscreenDisplayPreset, fullscreenDisplayPresets, resolveAutoDisplayPreset, windowDisplayPresets } from '../lib/format'
import { defaultGuestDriver, distroDownloadModeKey, filterDistributionsForModes, findDistroDownloadTask, isAndroidDriver, mapDistroDownloadToOptions, mergeDriverPlanOptions, restoreImageField, selectedAndroidMediaPath } from '../lib/guestDrivers'
import { findActiveInstallerTask, findRunningRestoreTask, taskStopAction, taskTitle } from '../lib/tasks'
import { useNetworkPlan } from '../lib/useNetworkPlan'
import { ARMNetwork } from './ARMNetwork'
import type { AndroidMediaReport, AutoInstallerProviderView, AutoInstallStartRequest, CachedInstaller, CreateOpts, CreatePlan, Distribution, DriverSummary, HostReport, Locale, OfficialAndroidPortal, ProvisionRequest, Release, Task, ValidationIssue, VMNetworkSettings } from '../types'
import { Button } from '../ui/controls'
import { Modal } from '../ui/dialog'
import { api } from '../wails'
import { AppleSLAConfirmDialog } from './AppleSLAConfirmDialog'
import { WizardSourceStep } from './createWizard/WizardSourceStep'
import { WizardSummaryStep } from './createWizard/WizardSummaryStep'
import { buildCreatePayload, buildSubmitRequests, defaultCreateOpts, SUMMARY_STEP, type WizardDraft, WizardSourceMode } from './createWizard/wizardDefaults'

/** Reopen the wizard where the user left it (e.g. after a failed create). */
export type { WizardDraft }

interface Props {
  locale: Locale
  host: HostReport
  drivers: DriverSummary[]
  fixedModeSupported?: boolean
  captureSupported?: boolean
  initialDriverID?: string
  tasks?: Task[]
  draft?: WizardDraft | null
  autoInstallers?: AutoInstallerProviderView[]
  onCancelTask: (id: string) => Promise<void>
  onClose: () => void
  onDriverCreated: (driverID: string, name: string) => void
  /** Called with the cleaned payload; the caller runs the create in the background. */
  onSubmit: (payload: CreateOpts, draft: WizardDraft, autoInstall?: AutoInstallStartRequest, provision?: ProvisionRequest) => void
}

/** Keep the ARM network draft separate from manual media and other drivers' options. */
export const CreateWizard: React.FC<Props> = ({
  locale, host, drivers, fixedModeSupported = false, captureSupported = false,
  initialDriverID, tasks = [], draft, autoInstallers = [],
  onCancelTask, onClose, onDriverCreated, onSubmit,
}) => {
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  const [step, setStep] = useState<1 | 2>(() => ((draft?.step ?? 1) >= SUMMARY_STEP ? SUMMARY_STEP : 1))
  const [reviewed, setReviewed] = useState((draft?.step ?? 1) >= SUMMARY_STEP)
  const [checking, setChecking] = useState(false)
  const [err, setErr] = useState('')
  const [issues, setIssues] = useState<ValidationIssue[]>([])
  const [cmdPreview, setCmdPreview] = useState('')
  const [driverID, setDriverID] = useState(() => {
    if (!draft && initialDriverID && drivers.some((d) => d.id === initialDriverID)) return initialDriverID
    const source = draft?.restoreImage ? 'ipsw' : draft?.opts ? 'offline' : undefined
    return defaultGuestDriver(drivers, host, source)?.id ?? ''
  })
  const [armMode, setArmMode] = useState<'ipsw' | 'manual'>('ipsw')
  const [armUplink, setArmUplink] = useState<string | null>('')
  const [driverOpts, setDriverOpts] = useState<Record<string, unknown>>(() =>
    driverID === STAMBHA_DRIVER_ID && draft?.restoreImage ? { restore_ipsw: draft.restoreImage.path } : {})
  const [restorePath, setRestorePath] = useState('')
  const [driverCreating, setDriverCreating] = useState(false)
  const [canceling, setCanceling] = useState(false)
  const [dependencyBusy, setDependencyBusy] = useState(false)
  const [dependencyRefresh, setDependencyRefresh] = useState(0)
  const [autoDraft, setAutoDraft] = useState<AutoInstallDraftFields>(() => defaultAutoInstallDraft())
  const [slaConfirmOpen, setSlaConfirmOpen] = useState(false)
  const [validationRefresh, setValidationRefresh] = useState(0)

  const armImageTask = [...tasks].reverse().find((task) => task.installer_kind === 'arm-ipsw')
  const activeDriver = drivers.find((d) => d.id === driverID)
  const runnerReady = driverRunnerReady(driverID, host)
  const legacyDriver = !!activeDriver && isMacOSDriver(activeDriver.id)
  const armInstall = driverID === STAMBHA_DRIVER_ID && activeDriver?.create_schema?.properties?.restore_ipsw
    ? armMode : undefined
  const hiddenFields = armInstall === 'ipsw'
    ? ['boot_volume', 'usb_image', 'media_bus', 'raw_disk', 'stela_args']
    : armInstall === 'manual' ? ['restore_ipsw', 'development_restore'] : []
  const restoreField = activeDriver && restoreImageField(activeDriver, host)
  const updateRestorePath = useCallback((path: string) => setRestorePath(path), [])

  const [distributions, setDistributions] = useState<Distribution[]>([])
  const [androidPortals, setAndroidPortals] = useState<OfficialAndroidPortal[]>([])
  const [androidMediaReport, setAndroidMediaReport] = useState<AndroidMediaReport | null>(null)
  const [driverPlan, setDriverPlan] = useState<CreatePlan | null>(null)
  const selectedDistro = typeof driverOpts.distro === 'string' ? driverOpts.distro : ''
  const distroModeKey = distroDownloadModeKey(driverPlan?.supported_source_modes)
  const distroTask = !legacyDriver && selectedDistro ? findDistroDownloadTask(tasks, selectedDistro, distroModeKey) : undefined
  const appliedDistroTaskRef = useRef('')
  const appliedDistroFieldsRef = useRef<{ driverID: string; distro: string; fields: string[] } | null>(null)
  const androidDriverSelected = !legacyDriver && isAndroidDriver(activeDriver)
  const androidMediaPath = androidDriverSelected ? selectedAndroidMediaPath(driverOpts) : ''

  useEffect(() => {
    if (legacyDriver || !activeDriver?.capabilities?.includes('create_plan')) {
      setDriverPlan(null)
      return
    }
    let active = true
    api.GetCreatePlan({ driver_id: driverID, source_mode: '', macos_version: '', distro: selectedDistro })
      .then((plan) => {
        if (!active || !plan) return
        setDriverPlan(plan)
        if (!touchedRef.current.has('name') && plan.recommended_name) {
          setOpts((prev) => ({ ...prev, name: plan.recommended_name }))
        }
        setDriverOpts((prev) => mergeDriverPlanOptions(prev, plan))
      })
      .catch((e) => console.warn('[wizard] GetCreatePlan (driver) failed:', e))
    return () => { active = false }
  }, [legacyDriver, driverID, activeDriver, selectedDistro])

  useEffect(() => {
    if (legacyDriver || androidDriverSelected || !activeDriver?.create_schema?.properties?.distro) {
      setDistributions([])
      return
    }
    let active = true
    api.ListDistributions()
      .then((list) => {
        if (!active) return
        const filtered = filterDistributionsForModes(list ?? [], driverPlan?.supported_source_modes)
        setDistributions(filtered)
        if (filtered.length > 0) {
          setDriverOpts((prev) => (prev.distro ? prev : { ...prev, distro: filtered[0].id }))
        }
      })
      .catch((e) => console.warn('[wizard] ListDistributions failed:', e))
    return () => { active = false }
  }, [legacyDriver, androidDriverSelected, activeDriver, driverPlan?.supported_source_modes])

  useEffect(() => {
    const prevApplied = appliedDistroFieldsRef.current
    if (prevApplied && (prevApplied.driverID !== driverID || prevApplied.distro !== selectedDistro)) {
      appliedDistroFieldsRef.current = null
      appliedDistroTaskRef.current = ''
      setDriverOpts((prev) => {
        let changed = false
        const next = { ...prev }
        for (const f of prevApplied.fields) {
          if (Object.prototype.hasOwnProperty.call(next, f) && next[f] !== '') {
            delete next[f]
            changed = true
          }
        }
        return changed ? next : prev
      })
    }
  }, [driverID, selectedDistro])

  useEffect(() => {
    if (!distroTask || distroTask.status !== 'done' || !distroTask.result) return
    const key = `${driverID}:${selectedDistro}:${distroTask.id}:${distroTask.updated_at}`
    if (appliedDistroTaskRef.current === key) return
    const mapped = mapDistroDownloadToOptions(distroTask.result, activeDriver?.create_schema?.properties)
    const fields = Object.keys(mapped)
    if (fields.length === 0) return
    appliedDistroTaskRef.current = key
    appliedDistroFieldsRef.current = { driverID, distro: selectedDistro, fields }
    setDriverOpts((prev) => ({ ...prev, ...mapped }))
  }, [distroTask, driverID, selectedDistro, activeDriver])

  useEffect(() => {
    if (!androidDriverSelected) {
      setAndroidPortals([])
      return
    }
    let active = true
    api.ListAndroidPortals()
      .then((list) => { if (active) setAndroidPortals(list ?? []) })
      .catch((e) => console.warn('[wizard] ListAndroidPortals failed:', e))
    return () => { active = false }
  }, [androidDriverSelected])

  useEffect(() => {
    if (!androidMediaPath) {
      setAndroidMediaReport(null)
      return
    }
    let active = true
    api.InspectAndroidMedia(androidMediaPath)
      .then((rep) => { if (active) setAndroidMediaReport(rep ?? null) })
      .catch((e) => {
        if (active) setAndroidMediaReport(null)
        console.warn('[wizard] InspectAndroidMedia failed:', e)
      })
    return () => { active = false }
  }, [androidMediaPath])

  const [opts, setOpts] = useState<CreateOpts>(() =>
    defaultCreateOpts({ host, locale, driverID, fixedModeSupported, captureSupported, draft }),
  )
  const [manualResolutionPicked, setManualResolutionPicked] = useState(() =>
    initialWizardManualResolution(draft?.opts ? { ...draft, opts: draft.opts } : null),
  )
  const [networkTouched, setNetworkTouched] = useState(!!draft?.opts)
  const touchedRef = useRef<Set<keyof CreateOpts>>(new Set(draft?.opts ? ['name', 'cpus', 'memory', 'disk_size', 'graphics', 'resolution', 'auto_resolution', 'network_mode', 'network', 'guest_lang'] : []))
  const set = (patch: Partial<CreateOpts>) => {
    for (const k of Object.keys(patch) as (keyof CreateOpts)[]) touchedRef.current.add(k)
    setOpts((o) => ({ ...o, ...patch }))
  }
  useEffect(() => {
    if (!legacyDriver || draft?.opts) return
    let active = true
    const reqSource = (opts.source_mode || 'offline') as 'offline' | 'apple' | 'installer' | 'disk'
    const reqVersion = reqSource === 'offline' || reqSource === 'apple' ? (opts.macos ?? '') : ''
    api.GetCreatePlan({ driver_id: driverID, source_mode: reqSource, macos_version: reqVersion })
      .then((plan) => {
        if (!active || !plan) return
        const t = touchedRef.current
        setOpts((prev) => {
          const next = { ...prev }
          if (!t.has('name') && plan.recommended_name) next.name = plan.recommended_name
          if (!t.has('cpus') && plan.cpus > 0) next.cpus = plan.cpus
          if (!t.has('memory') && plan.memory) next.memory = plan.memory
          if (!t.has('disk_size') && reqSource !== 'disk' && plan.disk_size) next.disk_size = plan.disk_size
          if (!t.has('disk_controller') && plan.disk_controller) next.disk_controller = plan.disk_controller
          if (!t.has('graphics') && plan.graphics) next.graphics = plan.graphics
          if (!t.has('gpu') && plan.gpu) next.gpu = plan.gpu
          if (!t.has('resolution') && !manualResolutionPicked && plan.resolution) next.resolution = plan.resolution
          if (!t.has('auto_resolution') && !manualResolutionPicked) next.auto_resolution = plan.auto_resolution
          if (!t.has('network_mode') && !networkTouched && plan.network_mode) {
            next.network_mode = plan.network_mode
            next.network = plan.network
          }
          if (!t.has('guest_lang') && plan.guest_lang) next.guest_lang = plan.guest_lang
          return next
        })
      })
      .catch((e) => console.warn('[wizard] GetCreatePlan failed:', e))
    return () => { active = false }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [legacyDriver, driverID, opts.source_mode, opts.macos])
  const networkMode = opts.network_mode ?? (opts.network ? 'nat' : 'off')
  const [networkAdapters, setNetworkAdapters] = useState<VMNetworkSettings['adapters'] | null>(null)
  const [networkError, setNetworkError] = useState<ParsedAppError | null>(null)
  const { plan: networkPlan, planning: networkPlanning, planError: networkPlanError } = useNetworkPlan(
    opts.name.trim(),
    networkMode,
    opts.uplink_guid ?? '',
    legacyDriver && step === SUMMARY_STEP && networkMode === 'bridge',
    `${dependencyRefresh}:${locale}`,
  )
  const networkBlocked = networkMode === 'bridge' && (networkPlanning || !!networkPlanError || !networkPlan || !opts.uplink_guid)

  useEffect(() => {
    if (!legacyDriver || step !== SUMMARY_STEP || networkMode !== 'bridge') return
    let active = true
    setNetworkError(null)
    api.ListNetworkAdapters()
      .then((list) => {
        if (!active) return
        setNetworkAdapters(list ?? [])
        const connected = (list ?? []).filter((adapter) => adapter.status === 'Up')
        if (connected.length === 1) {
          setOpts((current) => (current.uplink_guid ? current : { ...current, uplink_guid: connected[0].guid }))
        }
      })
      .catch((error) => { if (active) setNetworkError(parseAppError(error)) })
    return () => { active = false }
  }, [legacyDriver, step, networkMode, locale])

  const windowPresets = windowDisplayPresets(host, fixedModeSupported)
  const fullscreenPresets = fullscreenDisplayPresets(host)
  const activePresets: FullscreenDisplayPreset[] = opts.borderless ? fullscreenPresets : windowPresets
  const autoPreset = resolveAutoDisplayPreset(host, !!opts.borderless, fixedModeSupported)
  const effectiveOpts = useMemo(
    () => resolveEffectiveWizardOpts(opts, autoPreset),
    [opts, autoPreset.resolution],
  )

  const changeGraphics = (graphics: CreateOpts['graphics']) => {
    set(switchWizardGraphics({ graphics, manualResolutionPicked, autoPreset }))
  }
  const selectResolution = (value: string) => {
    setManualResolutionPicked(value !== AUTO_RESOLUTION_OPTION)
    set(selectWizardResolution(value, autoPreset))
  }
  const toggleBorderless = (borderless: boolean) => {
    set(toggleWizardBorderless({ borderless, opts, host, fixedModeSupported, windowPresets, fullscreenPresets }))
  }
  const handleNetworkMode = (mode: 'off' | 'nat' | 'bridge') => {
    setNetworkTouched(true)
    set({ network_mode: mode, network: mode !== 'off', ssh_port: mode === 'nat' ? opts.ssh_port : 0 })
  }

  useEffect(() => {
    if (step === SUMMARY_STEP) setReviewed(true)
  }, [step])

  // Offline releases come from Apple's catalog; downloaded ones are marked.
  const [releases, setReleases] = useState<Release[] | null>(null)
  const [cached, setCached] = useState<CachedInstaller[]>([])
  const [releasesErr, setReleasesErr] = useState('')
  useEffect(() => {
    if (!legacyDriver || opts.source_mode !== 'offline' || releases) return
    let live = true
    api.ListInstallers()
      .then((l) => { if (live) setCached(l ?? []) })
      .catch((e) => console.warn('[wizard] ListInstallers failed:', e))
    api.ListOfflineReleases()
      .then((list) => {
        if (!live) return
        setReleases(list ?? [])
        if (!opts.macos && list && list.length > 0) set({ macos: list[0].version })
      })
      .catch((e) => { if (live) setReleasesErr(String(e).replace(/^Error:\s*/, '')) })
    return () => { live = false }
  }, [legacyDriver, opts.source_mode])

  const isCached = (v: string) => cached.some((c) => c.kind === 'offline' && !c.partial && c.version === v)
  const activeRelease = (v: string) => findActiveInstallerTask(tasks, 'offline', v)
  const chosenRelease = releases?.find((r) => r.version === opts.macos)
  const needGB = chosenRelease && !isCached(chosenRelease.version) && !activeRelease(chosenRelease.version)
    ? Math.ceil((chosenRelease.size * 1.1) / 1e9)
    : 0

  useEffect(() => {
    if (!reviewed || issues.length === 0) return
    const onFocus = () => setValidationRefresh((n) => n + 1)
    window.addEventListener('focus', onFocus)
    return () => window.removeEventListener('focus', onFocus)
  }, [reviewed, issues.length])

  useEffect(() => {
    if (!legacyDriver || (!reviewed && step !== SUMMARY_STEP)) return
    let live = true
    setChecking(true)
    const timer = setTimeout(() => {
      const payload = buildCreatePayload(effectiveOpts, captureSupported)
      Promise.all([api.ValidateCreate(payload), api.PreviewCreate(payload)])
        .then(([iss, cmd]) => {
          if (!live) return
          setIssues(iss ?? [])
          setCmdPreview(cmd)
          setErr('')
        })
        .catch((e) => { if (live) setErr(parseAppError(e).summary) })
        .finally(() => { if (live) setChecking(false) })
    }, 200)
    return () => { live = false; clearTimeout(timer) }
  }, [legacyDriver, step, reviewed, effectiveOpts, validationRefresh, captureSupported])

  const pickDir = async () => {
    try {
      const dir = await api.PickDirectory(tr('vmDir'))
      if (dir) set({ dir })
    } catch (e) { setErr(parseAppError(e).summary) }
  }
  const pickFile = async (field: 'installer' | 'disk', pattern: string) => {
    try {
      const f = await api.PickFile(tr(field === 'installer' ? 'sourceInstaller' : 'sourceDisk'), pattern)
      if (f) set({ [field]: f })
    } catch (e) { setErr(parseAppError(e).summary) }
  }

  const handleSelectSource = (mode: WizardSourceMode) => {
    set({
      source_mode: mode,
      ...(opts.physical_disk_id ? { disk: '', disk_mode: 'copy', physical_disk_id: undefined } : {}),
      ...(mode === 'apple' ? { macos: 'tahoe' } : {}),
      ...(mode === 'offline' ? { macos: releases?.[0]?.version ?? opts.macos ?? '' } : {}),
      ...(!networkTouched ? { network: mode !== 'offline', network_mode: mode === 'offline' ? 'off' : 'nat', ssh_port: 0 } : {}),
    })
  }

  const macAutoInstaller = autoInstallers.find((p) => !p.guest_families?.length || p.guest_families.includes('macos'))
  const provisionSupported = legacyDriver && !opts.physical_disk_id && supportsOfflineProvisioningSource(opts.source_mode, opts.installer)
  const autoInstallSupported = legacyDriver && !opts.physical_disk_id && supportsAutoInstallerForSource(macAutoInstaller, opts.source_mode, opts.installer)
  const provisionActive = provisionSupported && autoDraft.enabled
  const autoInstallActive = autoInstallSupported && autoDraft.autoInstall
  const provisionErrorCount = provisionActive ? Object.keys(getAutoInstallFieldErrors(autoDraft)).length : 0
  const needsSLAConfirm = requiresAppleSLAConfirmation(provisionActive, autoInstallActive)
  const createBlocked = dependencyBusy || checking || !!err || issues.length > 0 || !cmdPreview || networkBlocked || provisionErrorCount > 0
  const totalIssues = issues.length + provisionErrorCount

  useEffect(() => {
    if (step !== SUMMARY_STEP || !needsSLAConfirm) setSlaConfirmOpen(false)
  }, [step, needsSLAConfirm])

  const submitCreate = (slaAccepted: boolean) => {
    if (createBlocked) return
    const payload = buildCreatePayload(effectiveOpts, captureSupported)
    const retryOpts: CreateOpts = effectiveOpts.physical_disk_id
      ? { ...effectiveOpts, disk: '', disk_mode: 'copy', physical_disk_id: undefined } : effectiveOpts
    const savedDraft: WizardDraft = { opts: retryOpts, step: SUMMARY_STEP, manualResolution: manualResolutionPicked }
    const { finalPayload, autoInstall, provision } = buildSubmitRequests({
      payload, autoDraft, provisionActive, autoInstallActive, macAutoInstaller, activeDriverID: activeDriver?.id, slaAccepted,
    })
    onSubmit(finalPayload, savedDraft, autoInstall, provision)
  }

  const handleCreate = () => {
    if (createBlocked) return
    if (needsSLAConfirm) { setSlaConfirmOpen(true); return }
    submitCreate(false)
  }

  /** Do not submit an incomplete bridge selection as an implicit NAT request. */
  const createWithDriver = async () => {
    if (armInstall === 'ipsw' && armUplink === null) return
    const name = opts.name.trim()
    setDriverCreating(true)
    setErr('')
    try {
      const options = { ...driverOpts }
      if (armInstall === 'ipsw' && armUplink) options.bridge_uplink = armUplink
      for (const key of hiddenFields) delete options[key]
      if (restoreField) options[restoreField] = restorePath.trim()
      await api.CreateVMWithDriver({ driver_id: driverID, name, dir: driverID === STAMBHA_DRIVER_ID ? '' : opts.dir, options })
      onDriverCreated(driverID, name)
      onClose()
    } catch (e) {
      const message = parseAppError(e).summary
      setErr(/\bcontext canceled\b/i.test(message) ? tr('toastCreateCanceled', { name }) : message)
    } finally {
      setCanceling(false)
      setDriverCreating(false)
    }
  }

  const restoreTask = driverCreating ? findRunningRestoreTask(tasks, driverID, opts.name) : undefined
  const modalTitle = legacyDriver ? `${tr('wizardTitle')}  ${step} / ${SUMMARY_STEP}` : tr('wizardTitle')
  const willStart = !!opts.start || autoInstallActive

  return (
    <>
      <Modal
        className="wizard-dialog v2-wizard-dialog"
        title={modalTitle}
        closeLabel={tr('close')}
        dismissable={!driverCreating && !slaConfirmOpen}
        onClose={onClose}
      >
        <div className="dialog-body v2-wiz-body">
          {!runnerReady && !driverCreating && <div className="notice notice-warn" role="status">{tr('diagFindingNivfoldDesc')}</div>}
          {err && <div className="notice notice-error" role="alert">{err}</div>}
          {restoreTask && (
            <div role="status" className="hstack">
              <span>{taskTitle(locale, restoreTask)}</span>
              <progress aria-label={taskTitle(locale, restoreTask)} max={100} value={restoreTask.percent >= 0 ? restoreTask.percent : undefined} />
            </div>
          )}

          <div key={step} className="step-anim">
            {step === 1 || !legacyDriver ? (
              <><WizardSourceStep
                locale={locale} host={host} drivers={drivers} driverID={driverID}
                activeDriver={activeDriver} legacyDriver={legacyDriver} restoreField={restoreField}
                restorePath={restorePath} driverOpts={driverOpts} driverCreating={driverCreating}
                tasks={tasks} draft={draft} opts={opts} releases={releases} releasesErr={releasesErr}
                needGB={needGB} armImageTask={armImageTask} isCached={isCached} activeRelease={activeRelease}
                onSelectDriver={(id) => { setDriverID(id); setArmMode('ipsw'); setDriverOpts({}); setDriverPlan(null); setRestorePath(''); setStep(1); setErr('') }}
                distributions={distributions}
                distroBootModes={driverPlan?.supported_source_modes ?? []}
                distroTask={distroTask}
                androidPortals={androidPortals}
                androidMediaReport={androidMediaReport}
                driverReadinessWarn={driverPlan && driverPlan.host_ready === false ? driverPlan.host_readiness_reason : ''}
                armMode={armInstall} hiddenFields={hiddenFields}
                onArmMode={(mode) => { setArmMode(mode); setErr('') }}
                onDriverOpts={setDriverOpts} onRestorePath={updateRestorePath} onCancelTask={onCancelTask}
                onErr={setErr} onSelectSource={handleSelectSource} onPatchOpts={set} onPickFile={pickFile}
              />
              {armInstall === 'ipsw' && <ARMNetwork name={opts.name.trim()} locale={locale} disabled={driverCreating} onDraft={setArmUplink} />}</>
            ) : (
              <WizardSummaryStep
                locale={locale} host={host} opts={effectiveOpts} releases={releases}
                cached={opts.source_mode === 'offline' && !!opts.macos && isCached(opts.macos)}
                captureSupported={captureSupported} windowPresets={windowPresets} activePresets={activePresets}
                autoPreset={autoPreset} networkMode={networkMode} networkAdapters={networkAdapters}
                networkError={networkError} networkPlan={networkPlan} networkPlanning={networkPlanning}
                networkPlanError={networkPlanError} issues={issues} provisionErrorCount={provisionErrorCount}
                checking={checking} command={cmdPreview} provisionSupported={provisionSupported}
                autoInstaller={autoInstallSupported ? macAutoInstaller : undefined}
                autoDraft={autoDraft} onAutoDraft={setAutoDraft} onBackToSource={() => setStep(1)}
                onPatchOpts={set} onChangeGraphics={changeGraphics} onSelectResolution={selectResolution}
                onToggleBorderless={toggleBorderless} onNetworkMode={handleNetworkMode}
                onDependencyBusy={setDependencyBusy} onDependencyInstalled={() => setDependencyRefresh((v) => v + 1)}
                onPickDir={() => void pickDir()}
              />
            )}
          </div>
        </div>

        <div className="dialog-foot v2-wiz-foot">
          {legacyDriver && step === SUMMARY_STEP ? (
            <Button variant="ghost" onClick={() => setStep(1)}>{tr('back')}</Button>
          ) : <span />}

          {restoreTask && (
            <Button
              variant="ghost"
              busy={canceling}
              disabled={canceling}
              onClick={async () => {
                setCanceling(true)
                try { await onCancelTask(restoreTask.id) }
                catch (e) { setErr(parseAppError(e).summary); setCanceling(false) }
              }}
            >
              {taskStopAction(locale, restoreTask).label}
            </Button>
          )}

          {!legacyDriver ? (
            <Button
              variant="primary"
              busy={driverCreating}
              disabled={!runnerReady || !activeDriver || !opts.name.trim() || driverCreating || (!!restoreField && !restorePath.trim()) ||
                (armInstall === 'ipsw' && (armUplink === null || !String(driverOpts.restore_ipsw ?? '').trim()))}
              onClick={() => void createWithDriver()}
            >
              {tr('createNow')}
            </Button>
          ) : step < SUMMARY_STEP ? (
            <Button variant="primary" disabled={dependencyBusy} onClick={() => setStep(SUMMARY_STEP)}>
              {tr('next')}
            </Button>
          ) : (
            <Button
              variant="primary"
              icon={willStart ? <Play size={13} aria-hidden="true" /> : undefined}
              disabled={createBlocked}
              title={totalIssues > 0 ? tr('issuesCount', { n: totalIssues }) : tr('createStartedHint')}
              onClick={handleCreate}
            >
              {tr('createNow')}
            </Button>
          )}
        </div>
      </Modal>

      {slaConfirmOpen && (
        <AppleSLAConfirmDialog
          locale={locale}
          confirmLabel={tr('appleSLAConfirmCreate')}
          onCancel={() => setSlaConfirmOpen(false)}
          onConfirm={() => { setSlaConfirmOpen(false); submitCreate(true) }}
        />
      )}
    </>
  )
}
