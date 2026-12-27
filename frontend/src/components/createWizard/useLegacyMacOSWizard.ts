import { useEffect, useMemo, useState } from 'react'
import { parseAppError, t } from '../../i18n'
import {
  AutoInstallDraftFields,
  defaultAutoInstallDraft,
  getAutoInstallFieldErrors,
  requiresAppleSLAConfirmation,
  supportsAutoInstallerForSource,
  supportsOfflineProvisioningSource,
} from '../../lib/autoInstallDraft'
import { AUTO_RESOLUTION_OPTION, initialWizardManualResolution, resolveEffectiveWizardOpts, selectWizardResolution, switchWizardGraphics, toggleWizardBorderless } from '../../lib/displayResolution'
import { FullscreenDisplayPreset, fullscreenDisplayPresets, resolveAutoDisplayPreset, windowDisplayPresets } from '../../lib/format'
import { findActiveInstallerTask } from '../../lib/tasks'
import type {
  AutoInstallerProviderView, AutoInstallStartRequest, CachedInstaller, CreateOpts,
  HostReport, Locale, ProvisionRequest, Release, Task,
  VMNetworkMode,
} from '../../types'
import { api } from '../../wails'
import type { WizardForm } from './useWizardForm'
import { useWizardNetwork } from './useWizardNetwork'
import { useWizardValidation } from './useWizardValidation'
import { buildCreatePayload, buildSubmitRequests, SUMMARY_STEP, type WizardDraft, type WizardSourceMode } from './wizardDefaults'

interface LegacyWizardParams {
  driverID: string | undefined
  form: WizardForm
  locale: Locale
  host: HostReport
  tasks: Task[]
  draft?: WizardDraft | null
  fixedModeSupported: boolean
  captureSupported: boolean
  autoInstallers: AutoInstallerProviderView[]
  onSubmit: (payload: CreateOpts, draft: WizardDraft, autoInstall?: AutoInstallStartRequest, provision?: ProvisionRequest) => void
}

function useOfflineReleases(enabled: boolean, form: WizardForm, tasks: Task[]) {
  const { opts, setOpts } = form
  // Offline releases come from Apple's catalog; downloaded ones are marked.
  const [releases, setReleases] = useState<Release[] | null>(null)
  const [cached, setCached] = useState<CachedInstaller[]>([])
  const [releasesErr, setReleasesErr] = useState('')

  useEffect(() => {
    if (!enabled) return
    let live = true
    api.ListInstallers()
      .then((l) => { if (live) setCached(l ?? []) })
      .catch((e) => console.warn('[wizard] ListInstallers failed:', e))
    return () => { live = false }
  }, [enabled])

  useEffect(() => {
    if (!enabled || releases) return
    let live = true
    setReleasesErr('')
    api.ListOfflineReleases()
      .then((list) => {
        if (!live) return
        setReleases(list ?? [])
        const first = list?.[0]
        if (first) setOpts((prev) => prev.macos ? prev : { ...prev, macos: first.version })
      })
      .catch((e) => { if (live) setReleasesErr(String(e).replace(/^Error:\s*/, '')) })
    return () => { live = false }
  }, [enabled, releases, setOpts])

  const isCached = (v: string) => cached.some((c) => c.kind === 'offline' && !c.partial && c.version === v)
  const activeRelease = (v: string) => findActiveInstallerTask(tasks, 'offline', v)
  const chosenRelease = releases?.find((r) => r.version === opts.macos)
  const needGB = chosenRelease && !isCached(chosenRelease.version) && !activeRelease(chosenRelease.version)
    ? Math.ceil((chosenRelease.size * 1.1) / 1e9)
    : 0

  return { releases, releasesErr, isCached, activeRelease, needGB }
}

export function useLegacyMacOSWizard({
  driverID, form, locale, host, tasks, draft, fixedModeSupported, captureSupported, autoInstallers, onSubmit,
}: LegacyWizardParams) {
  const { opts, setOpts, patch, touched, err, setErr } = form
  const enabled = driverID !== undefined
  const [step, setStep] = useState<1 | 2>(() => ((draft?.step ?? 1) >= SUMMARY_STEP ? SUMMARY_STEP : 1))
  const [reviewed, setReviewed] = useState((draft?.step ?? 1) >= SUMMARY_STEP)
  const [autoDraft, setAutoDraft] = useState<AutoInstallDraftFields>(() => defaultAutoInstallDraft())
  const [slaConfirmOpen, setSlaConfirmOpen] = useState(false)
  const [manualResolutionPicked, setManualResolutionPicked] = useState(() =>
    initialWizardManualResolution(draft?.opts ? { ...draft, opts: draft.opts } : null),
  )
  const [networkTouched, setNetworkTouched] = useState(!!draft?.opts)
  const offline = useOfflineReleases(enabled && opts.source_mode === 'offline', form, tasks)
  const { networkBlocked, dependencyBusy, summary: network } = useWizardNetwork(form, enabled && step === SUMMARY_STEP, locale)

  useEffect(() => {
    if (driverID === undefined || draft?.opts) return
    let active = true
    const reqSource = opts.source_mode || 'offline'
    const reqVersion = reqSource === 'offline' || reqSource === 'apple' ? (opts.macos ?? '') : ''
    api.GetCreatePlan({ driver_id: driverID, source_mode: reqSource, macos_version: reqVersion })
      .then((plan) => {
        if (!active || !plan) return
        const edited = touched.current
        setOpts((prev) => {
          const next = { ...prev }
          if (!edited.has('name') && plan.recommended_name) next.name = plan.recommended_name
          if (!edited.has('cpus') && plan.cpus > 0) next.cpus = plan.cpus
          if (!edited.has('memory') && plan.memory) next.memory = plan.memory
          if (!edited.has('disk_size') && reqSource !== 'disk' && plan.disk_size) next.disk_size = plan.disk_size
          if (!edited.has('disk_controller') && plan.disk_controller) next.disk_controller = plan.disk_controller
          if (!edited.has('graphics') && plan.graphics) next.graphics = plan.graphics
          if (!edited.has('gpu') && plan.gpu) next.gpu = plan.gpu
          if (!edited.has('resolution') && plan.resolution) next.resolution = plan.resolution
          if (!edited.has('auto_resolution')) next.auto_resolution = plan.auto_resolution
          if (!edited.has('network_mode') && plan.network_mode) {
            next.network_mode = plan.network_mode
            next.network = plan.network
          }
          if (!edited.has('guest_lang') && plan.guest_lang) next.guest_lang = plan.guest_lang
          return next
        })
      })
      .catch((e) => console.warn('[wizard] GetCreatePlan failed:', e))
    return () => { active = false }
  }, [driverID, draft?.opts, opts.source_mode, opts.macos, touched, setOpts])

  const windowPresets = windowDisplayPresets(host, fixedModeSupported)
  const fullscreenPresets = fullscreenDisplayPresets(host)
  const activePresets: FullscreenDisplayPreset[] = opts.borderless ? fullscreenPresets : windowPresets
  const autoPreset = resolveAutoDisplayPreset(host, !!opts.borderless, fixedModeSupported)
  const effectiveOpts = useMemo(
    () => resolveEffectiveWizardOpts(opts, autoPreset),
    [opts, autoPreset.resolution],
  )
  const { issues, checking, cmdPreview } = useWizardValidation(enabled && reviewed, step, effectiveOpts, captureSupported, setErr)

  const changeGraphics = (graphics: CreateOpts['graphics']) => {
    patch(switchWizardGraphics({ graphics, manualResolutionPicked, autoPreset }))
  }
  const selectResolution = (value: string) => {
    setManualResolutionPicked(value !== AUTO_RESOLUTION_OPTION)
    patch(selectWizardResolution(value, autoPreset))
  }
  const toggleBorderless = (borderless: boolean) => {
    patch(toggleWizardBorderless({ borderless, opts, host, fixedModeSupported, windowPresets, fullscreenPresets }))
  }
  const handleNetworkMode = (mode: VMNetworkMode) => {
    setNetworkTouched(true)
    // A plugin network VM is created offline; the manager attaches the plugin afterward.
    const provider = mode === 'provider' ? (opts.network_provider || network.networkProviders[0]?.ref || '') : opts.network_provider
    patch({ network_mode: mode, network: mode !== 'off' && mode !== 'provider', ssh_port: mode === 'nat' ? opts.ssh_port : 0, network_provider: provider })
  }

  const pickDir = async () => {
    try {
      const dir = await api.PickDirectory(t(locale, 'vmDir'))
      if (dir) patch({ dir })
    } catch (e) { setErr(parseAppError(e).summary) }
  }
  const pickFile = async (field: 'installer' | 'disk', pattern: string) => {
    try {
      const f = await api.PickFile(t(locale, field === 'installer' ? 'sourceInstaller' : 'sourceDisk'), pattern)
      if (f) patch({ [field]: f })
    } catch (e) { setErr(parseAppError(e).summary) }
  }

  const handleSelectSource = (mode: WizardSourceMode) => {
    patch({
      source_mode: mode,
      ...(opts.physical_disk_id ? { disk: '', disk_mode: 'copy', physical_disk_id: undefined } : {}),
      ...(mode === 'apple' ? { macos: 'tahoe' } : {}),
      ...(mode === 'offline' ? { macos: offline.releases?.[0]?.version ?? opts.macos ?? '' } : {}),
      ...(!networkTouched ? { network: mode !== 'offline', network_mode: mode === 'offline' ? 'off' : 'nat', ssh_port: 0 } : {}),
    })
  }

  const macAutoInstaller = autoInstallers.find((p) => !p.guest_families?.length || p.guest_families.includes('macos'))
  const provisionSupported = enabled && !opts.physical_disk_id && supportsOfflineProvisioningSource(opts.source_mode, opts.installer)
  const autoInstallSupported = enabled && !opts.physical_disk_id && supportsAutoInstallerForSource(macAutoInstaller, opts.source_mode, opts.installer)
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
    if (!enabled || createBlocked) return
    const payload = buildCreatePayload(effectiveOpts, captureSupported)
    const retryOpts: CreateOpts = effectiveOpts.physical_disk_id
      ? { ...effectiveOpts, disk: '', disk_mode: 'copy', physical_disk_id: undefined } : effectiveOpts
    const savedDraft: WizardDraft = { opts: retryOpts, step: SUMMARY_STEP, manualResolution: manualResolutionPicked }
    const { finalPayload, autoInstall, provision } = buildSubmitRequests({
      payload, autoDraft, provisionActive, autoInstallActive, macAutoInstaller, activeDriverID: driverID, slaAccepted,
    })
    onSubmit(finalPayload, savedDraft, autoInstall, provision)
  }

  const handleCreate = () => {
    if (createBlocked) return
    if (needsSLAConfirm) { setSlaConfirmOpen(true); return }
    submitCreate(false)
  }

  return {
    step, dependencyBusy, createBlocked, totalIssues, handleCreate, slaConfirmOpen,
    willStart: !!opts.start || autoInstallActive,
    back: () => setStep(1),
    review: () => { setReviewed(true); setStep(SUMMARY_STEP) },
    cancelSLA: () => setSlaConfirmOpen(false),
    confirmSLA: () => { setSlaConfirmOpen(false); submitCreate(true) },
    source: { ...offline, onSelectSource: handleSelectSource, onPickFile: pickFile },
    summary: {
      ...network, opts: effectiveOpts, releases: offline.releases,
      cached: opts.source_mode === 'offline' && !!opts.macos && offline.isCached(opts.macos),
      captureSupported, windowPresets, activePresets, autoPreset,
      issues, provisionErrorCount, checking, command: cmdPreview, provisionSupported,
      autoInstaller: autoInstallSupported ? macAutoInstaller : undefined,
      autoDraft, onAutoDraft: setAutoDraft, onPatchOpts: patch, onChangeGraphics: changeGraphics,
      onSelectResolution: selectResolution, onToggleBorderless: toggleBorderless,
      onNetworkMode: handleNetworkMode, onPickDir: pickDir,
    },
  }
}
