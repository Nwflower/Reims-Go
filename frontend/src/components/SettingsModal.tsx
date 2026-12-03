import * as Alert from '@radix-ui/react-alert-dialog'
import { Check, CircleAlert, Copy, Cpu, Eye, EyeOff, FolderPlus, HardDrive, Info, Keyboard, LucideIcon, Monitor, Shuffle, Trash2, Wrench } from 'lucide-react'
import React, { Suspense, lazy, useEffect, useMemo, useRef, useState } from 'react'
import '../i18n/domains/settings.gen'
import { I18nKey, parseAppError, t } from '../i18n'
import {
  GUEST_LANG_PRESETS,
  guestLangOptions,
  MEMORY_MARKS,
  findGPU,
  formatBytes,
  gpuCompatHint,
  gpuOptionValue,
  humanDisplayFallbackName,
  humanDisplayMeta,
  humanDisplayTitle,
  memorySafeLimitGB,
  parseMemoryGB,
  recommendedCPUs,
  canKeepDisplayPreset,
  fullscreenDisplayPresets,
  FullscreenDisplayPreset,
  hidpiLooksLike,
  hostDisplayAdvice,
  hostDisplayDesc,
  windowDisplayPresets,
  recommendedMemoryGB,
  recommendedResolution,
  shortGPUName,
  sortDisplaysForPicker,
  sshCommand,
} from '../lib/format'
import { applyKernelIrqchip, findOptimization, kernelIrqchipHint, parseKernelIrqchip } from '../lib/optimizations'
import { useVMStats } from '../lib/vmStats'
import { createKeymapRequests, keymapPresetUpdate, keymapUpdate, type KeymapState } from '../lib/vmKeymap'
import { createVMSettingRequests, type VMSettingState } from '../lib/vmSettingRequests'
import { DiskCompactResult, DiskResizeResult, DisplayInfo, DriveShareSettings, HostReport, Locale, Optimization, PluginInfo, SetOpts, SharedFolderInfo, SharedFolderMode, SharedFolderSettings, SMBIOSIdentity, ValidationIssue, VMAffinityStatus, VMDetail, VMStats } from '../types'
import { Button, IconButton } from '../ui/controls'
import { Modal } from '../ui/dialog'
import { NumberField, OptionCards, PopupSelect, RangeField, ScreenArt, Segmented, SetGroup, SetRow, SetValue, Switch } from '../ui/settings'
import type { ToastInput } from '../ui/toast'
import { api } from '../wails'
import type { app as WailsApp } from '../../wailsjs/go/models'
import { formatAffinitySummary } from './AffinityDialog'
import { VMNetworkSettings } from './VMNetworkSettings'
import type { VMKeymapPreset, VMKeymapHostModifier, VMKeymapGuestModifier } from '../types'

const SchemaForm = lazy(() => import('./SchemaForm').then((m) => ({ default: m.SchemaForm })))

// VM settings (see docs/design-guidelines.md): edits are staged here and written in
// one `reims-ctl set` on Save, because upstream applies every change on the
// next start. Each row marks itself when it differs from the VM's current
// value and can be put back on its own.

type Cat = 'general' | 'compute' | 'display' | 'storage' | 'input' | 'advanced'

const CATS: { id: Cat; label: I18nKey; icon: LucideIcon }[] = [
  { id: 'general', label: 'catGeneral', icon: Info },
  { id: 'compute', label: 'catCompute', icon: Cpu },
  { id: 'display', label: 'catGraphics', icon: Monitor },
  { id: 'storage', label: 'catStorageNet', icon: HardDrive },
  { id: 'input', label: 'catInputAudio', icon: Keyboard },
  { id: 'advanced', label: 'catAdvanced', icon: Wrench },
]

type Field = Exclude<keyof SetOpts, 'name' | 'env'>

const FIELD_CAT: Record<Field, Cat> = {
  guest_lang: 'general',
  cpus: 'compute',
  memory: 'compute',
  nested_virt: 'compute',
  graphics: 'display',
  gpu: 'display',
  resolution: 'display',
  displays: 'display',
  borderless: 'display',
  disk_controller: 'storage',
  network: 'storage',
  ssh_port: 'storage',
  capture: 'input',
  audio: 'input',
  audio_backend: 'input',
  logs: 'advanced',
  log_level: 'advanced',
  stop_timeout: 'advanced',
  extra_args: 'advanced',
}
const FIELDS = Object.keys(FIELD_CAT) as Field[]

const LOG_LEVELS = ['error', 'warn', 'info', 'debug', 'trace'] as const
const CUSTOM = '__custom'
const PRIMARY_DISPLAY_OPT = '__primary'
const RES_RE = /^\s*\d{3,5}\s*[x×]\s*\d{3,5}\s*$/i

type VMTimezoneStatus = Awaited<ReturnType<typeof api.GetVMTimezoneWithDriver>>

const GUEST_TOOLS_INSTALL_CMD = 'sh /Volumes/REIMSTOOLS/Install-Reims-Tools.command'
const GUEST_TIMEZONE_APPLY_CMD = 'sh /Volumes/REIMSTOOLS/Apply-Timezone.command'

const GUEST_TIMEZONE_PRESETS: ReadonlyArray<{ value: string; labelKey: I18nKey; detail?: string }> = [
  { value: 'Asia/Shanghai', labelKey: 'guestTimezoneShanghai', detail: 'Asia/Shanghai' },
  { value: 'Asia/Hong_Kong', labelKey: 'guestTimezoneHongKong', detail: 'Asia/Hong_Kong' },
  { value: 'Asia/Taipei', labelKey: 'guestTimezoneTaipei', detail: 'Asia/Taipei' },
  { value: 'Asia/Tokyo', labelKey: 'guestTimezoneTokyo', detail: 'Asia/Tokyo' },
  { value: 'Asia/Seoul', labelKey: 'guestTimezoneSeoul', detail: 'Asia/Seoul' },
  { value: 'Asia/Singapore', labelKey: 'guestTimezoneSingapore', detail: 'Asia/Singapore' },
  { value: 'Europe/London', labelKey: 'guestTimezoneLondon', detail: 'Europe/London' },
  { value: 'Europe/Berlin', labelKey: 'guestTimezoneBerlin', detail: 'Europe/Berlin' },
  { value: 'America/Los_Angeles', labelKey: 'guestTimezoneLosAngeles', detail: 'America/Los_Angeles' },
  { value: 'America/New_York', labelKey: 'guestTimezoneNewYork', detail: 'America/New_York' },
  { value: 'Australia/Sydney', labelKey: 'guestTimezoneSydney', detail: 'Australia/Sydney' },
  { value: 'UTC', labelKey: 'guestTimezoneUTC' },
]

const normPath = (s: string | undefined) => (s ?? '').replace(/\//g, '\\').toLowerCase()
const normRes = (s: string | undefined) => (s ?? '').replace(/\s/g, '').replace(/×/g, 'x').toLowerCase()

function maskIdentity(v: string | undefined, head = 4, tail = 4): string {
  const s = (v ?? '').trim()
  if (!s) return '—'
  if (s.length <= head + tail) return '•'.repeat(s.length)
  return `${s.slice(0, head)}••••${s.slice(-tail)}`
}

/** Whether two values of a field mean the same thing to reims-ctl. */
function same(field: Field, a: SetOpts[Field], b: SetOpts[Field]): boolean {
  switch (field) {
    case 'memory': return parseMemoryGB(a as string) === parseMemoryGB(b as string)
    case 'gpu': return normPath(a as string) === normPath(b as string)
    case 'resolution': return normRes(a as string) === normRes(b as string)
    case 'log_level':
    case 'extra_args':
    case 'audio_backend':
    case 'guest_lang': return String(a ?? '').trim() === String(b ?? '').trim()
    default: return a === b
  }
}

function baseline(detail: VMDetail, host: HostReport): SetOpts {
  // Match the stored ICD path to the host's spelling so the GPU card lights up.
  const icd = (host.gpus ?? []).find((g) => normPath(g.vulkan_icd) === normPath(detail.gpu))?.vulkan_icd
  return {
    name: detail.name,
    cpus: detail.cpus,
    memory: detail.memory,
    nested_virt: detail.nested_virt,
    graphics: detail.graphics,
    displays: detail.displays || 1,
    disk_controller: detail.disk_controller,
    resolution: detail.resolution,
    borderless: detail.borderless,
    capture: detail.capture,
    gpu: icd ?? (detail.gpu || 'auto'),
    logs: detail.logs,
    log_level: detail.log_level,
    audio: detail.audio,
    audio_backend: detail.audio_backend || 'auto',
    network: detail.network,
    ssh_port: detail.ssh_port,
    stop_timeout: detail.stop_timeout,
    extra_args: detail.extra_args,
    guest_lang: detail.guest_lang || 'en-US:0',
  }
}

interface Props {
  locale: Locale
  detail: VMDetail
  driverID: string
  stats?: VMStats | null
  host: HostReport
  fixedModeSupported?: boolean
  optimizations?: Optimization[]
  running: boolean
  onCopy?: (text: string) => void
  onDiskChanged?: () => void
  onOpenAffinity?: () => void
  affinityVersion?: number
  /** Re-probe the host, e.g. after Windows' processor scheduling may have changed. */
  onHostChanged?: () => void
  onToast: (toast: ToastInput) => void
  onClose: () => void
  onSaved: () => void
}

export const SettingsModal: React.FC<Props> = ({ locale, detail, driverID, stats, host, fixedModeSupported = false, optimizations, running, onCopy, onDiskChanged, onOpenAffinity, affinityVersion = 0, onHostChanged, onToast, onClose, onSaved }) => {
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  const irqOpt = findOptimization(optimizations, 'kernel_irqchip')
  const base = useMemo(() => baseline(detail, host), [detail, host])

  const [cat, setCat] = useState<Cat>('compute')
  const [busy, setBusy] = useState(false)
  const [issues, setIssues] = useState<ValidationIssue[]>([])
  const [err, setErr] = useState('')
  const [form, setForm] = useState<SetOpts>(base)
  const [resizeInput, setResizeInput] = useState('+64G')
  const [diskOpBusy, setDiskOpBusy] = useState<'resize' | 'compact' | 'optimize' | ''>('')
  const [resizeResult, setResizeResult] = useState<DiskResizeResult | null>(null)
  const [compactResult, setCompactResult] = useState<DiskCompactResult | null>(null)
  const [optimizeResult, setOptimizeResult] = useState<DiskCompactResult | null>(null)
  const [driveSettings, setDriveSettings] = useState<DriveShareSettings | null>(null)
  const [driveBusy, setDriveBusy] = useState(false)
  const driveBusyRef = useRef(false)
  const activeVMNameRef = useRef(detail.name)
  activeVMNameRef.current = detail.name
  const [driveErr, setDriveErr] = useState('')
  const [folderSettings, setFolderSettings] = useState<SharedFolderSettings | null>(null)
  const [folderBusy, setFolderBusy] = useState(false)
  const folderBusyRef = useRef(false)
  const folderOpSeqRef = useRef(0)
  const [folderErr, setFolderErr] = useState('')
  const [confirmRWFolder, setConfirmRWFolder] = useState<SharedFolderInfo | null>(null)
  const liveStats = useVMStats(driverID, detail.name, running) ?? stats
  const gtConnected = liveStats?.guest_tools_connected ?? detail.guest_tools_connected ?? false
  const gtAgentVersion = liveStats?.guest_tools_agent_version ?? detail.guest_tools_agent_version ?? 0
  const [affinityStatus, setAffinityStatus] = useState<VMAffinityStatus | null>(null)
  const [displayStatus, setDisplayStatus] = useState<WailsApp.VMDisplayStatus | null>(null)
  const [displayBusy, setDisplayBusy] = useState(false)
  const [displayErr, setDisplayErr] = useState('')
  const displayBusyRef = useRef(false)
  const displayReqSeqRef = useRef(0)
  const [{ keymap, error: keymapErr, busy: keymapBusy }, setKeymapState] = useState<KeymapState>({ keymap: null, error: '', busy: false })
  const [keymapRequests] = useState(() => createKeymapRequests(api, () => activeVMNameRef.current,
    (patch) => setKeymapState((state) => ({ ...state, ...patch }))))
  const [vmPlugins, setVmPlugins] = useState<PluginInfo[]>([])
  const [vmPluginVals, setVmPluginVals] = useState<Record<string, Record<string, unknown>>>({})
  const vmPluginSettingsSaveQueues = useRef(new Map<string, Promise<void>>())
  const vmSettingsKey = `${driverID}:${detail.name}`
  const activeVMKeyRef = useRef(vmSettingsKey)
  activeVMKeyRef.current = vmSettingsKey
  const [{ value: tzStatus, error: tzErr, busy: tzBusy }, setTzState] = useState<VMSettingState<VMTimezoneStatus>>({ value: null, error: '', busy: false })
  const [tzRequests] = useState(() => createVMSettingRequests<VMTimezoneStatus>(() => activeVMKeyRef.current,
    (patch) => setTzState((state) => ({ ...state, ...patch }))))
  const [smbios, setSmbios] = useState<SMBIOSIdentity | null>(null)
  const [smbiosErr, setSmbiosErr] = useState('')
  const [smbiosReveal, setSmbiosReveal] = useState(false)
  const [smbiosOpen, setSmbiosOpen] = useState(false)
  const [smbiosDraft, setSmbiosDraft] = useState<SMBIOSIdentity | null>(null)
  const [smbiosBusy, setSmbiosBusy] = useState<'' | 'generate' | 'apply'>('')
  const [smbiosModalErr, setSmbiosModalErr] = useState('')
  const [smbiosApplied, setSmbiosApplied] = useState(false)
  const pane = useRef<HTMLDivElement>(null)

  useEffect(() => {
    let live = true
    setResizeResult(null)
    setCompactResult(null)
    setOptimizeResult(null)
    Promise.all([api.ListPlugins(), api.GetVMPluginSettings(vmSettingsKey)])
      .then(([list, vals]) => {
        if (!live) return
        const activeWithVM = (list ?? []).filter((p) => (p.state === 'active' || p.state === 'degraded') && !!p.settings)
        setVmPlugins(activeWithVM)
        setVmPluginVals((vals ?? {}) as Record<string, Record<string, unknown>>)
      })
      .catch((e) => console.warn('[settings] load VM plugin settings failed:', e))
    return () => { live = false }
  }, [driverID, detail.name])

  const updateVMPluginSetting = (pluginID: string, patch: Record<string, unknown>) => {
    setVmPluginVals((prev) => ({ ...prev, [pluginID]: { ...prev[pluginID], ...patch } }))
    const queueKey = JSON.stringify([pluginID, vmSettingsKey])
    const previous = vmPluginSettingsSaveQueues.current.get(queueKey) ?? Promise.resolve()
    const save = previous.catch((error) => {
      console.warn('[settings] previous plugin save failed:', error)
    }).then(() => api.SetPluginSettings(pluginID, vmSettingsKey, patch))
    vmPluginSettingsSaveQueues.current.set(queueKey, save)
    void save.catch((e) => setErr(parseAppError(e).summary)).finally(() => {
      if (vmPluginSettingsSaveQueues.current.get(queueKey) === save) {
        vmPluginSettingsSaveQueues.current.delete(queueKey)
      }
    })
  }

  const renderVMPluginGroup = (group: string) => {
    const matched = vmPlugins.filter((p) => p.settings && (p.settings['x-group'] === group || Object.values(p.settings.properties ?? {}).some((prop) => prop['x-group'] === group)))
    if (matched.length === 0) return null
    return (
      <Suspense fallback={null}>
        {matched.map((p) => (
          <SchemaForm
            key={p.id}
            locale={locale}
            schema={p.settings!}
            values={vmPluginVals[p.id] ?? {}}
            scopeFilter="vm"
            groupFilter={group}
            onChange={(_, patch) => updateVMPluginSetting(p.id, patch)}
          />
        ))}
      </Suspense>
    )
  }

  const connectedDisplays = useMemo<DisplayInfo[]>(
    () => sortDisplaysForPicker(displayStatus?.displays ?? host.displays ?? []),
    [displayStatus, host.displays],
  )
  const activeTargetDisplay = displayStatus
    ? connectedDisplays.find((d) => d.name === displayStatus.effective_display)
    : host.primary_display
  const displayProfile = useMemo(() => displayStatus ? {
    ...host,
    primary_display: activeTargetDisplay,
    display_presets: displayStatus.display_presets,
    fullscreen_hidpi: displayStatus.fullscreen_hidpi,
    hidpi_advice: displayStatus.hidpi_advice,
    recommended_resolution: undefined,
  } : host, [host, displayStatus, activeTargetDisplay])
  const presets = windowDisplayPresets(displayProfile, fixedModeSupported)
  const fsPresets = fullscreenDisplayPresets(displayProfile)
  const activePresets: FullscreenDisplayPreset[] = form.borderless ? fsPresets : presets
  const presetHit = activePresets.some((p) => same('resolution', p.resolution, form.resolution))
  const [forceCustomRes, setCustomRes] = useState(false)
  const customRes = forceCustomRes || !presetHit
  const [customLog, setCustomLog] = useState(!!form.log_level && !(LOG_LEVELS as readonly string[]).includes(form.log_level))

  // The detail the panel opened with can be a stale one (reopened right after
  // a save, before the refreshed detail arrives): follow newer details until
  // the person changes something.
  const edited = useRef(false)
  useEffect(() => {
    if (edited.current) return
    setForm(base)
    setCustomRes(false)
    setCustomLog(!!base.log_level && !(LOG_LEVELS as readonly string[]).includes(base.log_level))
  }, [base])

  const set = (patch: Partial<SetOpts>) => {
    edited.current = true
    setForm((f) => ({ ...f, ...patch }))
    const touched = Object.keys(patch)
    setIssues((list) => list.filter((i) => !touched.includes(i.field)))
  }
  const dirty = (f: Field) => !same(f, form[f], base[f])
  const reset = (f: Field) => () => {
    set({ [f]: base[f] } as Partial<SetOpts>)
    if (f === 'resolution' || f === 'borderless') setCustomRes(false)
    if (f === 'log_level') setCustomLog(!!base.log_level && !(LOG_LEVELS as readonly string[]).includes(base.log_level))
  }
  const changed = FIELDS.filter(dirty)
  const changedIn = (c: Cat) => changed.filter((f) => FIELD_CAT[f] === c).length
  const issueOf = (f: Field) => issues.find((i) => i.field === f)?.message
  const issueIn = (c: Cat) => issues.some((i) => FIELD_CAT[i.field as Field] === c) || (c === 'display' && resBad)
  const strayIssues = issues.filter((i) => !(i.field in FIELD_CAT))

  // Inline checks the backend would also reject, so the row says it first.
  const resBad = customRes && !RES_RE.test(form.resolution ?? '')
  const sshOn = (form.ssh_port ?? 0) > 0
  const localBlock = resBad
  const nestedVirtAvailable = host.whpx === 'ready' && host.whpx_caps?.nested_vmx && !host.needs_cold_reboot_workaround

  const rowProps = (f: Field) => ({
    field: f,
    dirty: dirty(f),
    onReset: reset(f),
    resetLabel: tr('resetField'),
    error: issueOf(f),
  })

  // Scroll the first row with an error into view after switching to its page.
  useEffect(() => {
    if (issues.length === 0) return
    const el = pane.current?.querySelector<HTMLElement>('[data-error]')
    el?.scrollIntoView({ block: 'nearest', behavior: 'smooth' })
  }, [issues, cat])

  useEffect(() => {
    let active = true
    folderOpSeqRef.current += 1
    folderBusyRef.current = false
    setFolderBusy(false)
    setDriveSettings(null)
    setDriveErr('')
    setFolderSettings(null)
    setFolderErr('')
    setConfirmRWFolder(null)
    api.GetVMDriveShareSettings(detail.name)
      .then((settings) => { if (active) setDriveSettings(settings) })
      .catch((e) => { if (active) setDriveErr(parseAppError(e).summary) })
    api.GetVMSharedFolderSettings(detail.name)
      .then((settings) => { if (active) setFolderSettings(settings) })
      .catch((e) => { if (active) setFolderErr(formatFolderError(e)) })
    return () => { active = false }
  }, [detail.name])

  useEffect(() => {
    let active = true
    api.GetVMAffinityWithDriver(driverID, detail.name)
      .then((st) => { if (active) setAffinityStatus(st) })
      .catch((e) => console.warn('[settings] GetVMAffinityWithDriver failed:', e))
    return () => { active = false }
  }, [detail.name, running, affinityVersion])

  const hostDisplaysSig = (host.displays ?? [])
    .map((d) => `${d.name ?? ''}:${d.friendly_name ?? ''}:${d.width}x${d.height}@${d.scale_pct}:${d.refresh_hz ?? 0}:${d.work_width ?? 0}x${d.work_height ?? 0}:${d.primary ? 1 : 0}`)
    .join('|')

  useEffect(() => {
    displayReqSeqRef.current += 1
    displayBusyRef.current = false
    setDisplayStatus(null)
    setDisplayBusy(false)
    setDisplayErr('')
  }, [driverID, detail.name])

  useEffect(() => {
    let active = true
    const reqSeq = displayReqSeqRef.current
    if (displayBusyRef.current) return () => { active = false }
    api.GetVMDisplayWithDriver(driverID, detail.name)
      .then((st) => {
        if (active && displayReqSeqRef.current === reqSeq) {
          setDisplayStatus(st)
          setDisplayErr('')
        }
      })
      .catch((e) => {
        if (active && displayReqSeqRef.current === reqSeq) {
          setDisplayErr(parseAppError(e).summary)
        }
      })
    return () => { active = false }
  }, [driverID, detail.name, running, hostDisplaysSig, cat === 'display'])

  useEffect(() => {
    setTzState({ value: null, error: '', busy: tzRequests.isWriting(vmSettingsKey) })
  }, [vmSettingsKey, tzRequests])

  useEffect(() => {
    if (cat !== 'general') return
    const { refresh, stop } = tzRequests.watch(vmSettingsKey, () => api.GetVMTimezoneWithDriver(driverID, detail.name))
    void refresh()
    const timer = window.setInterval(refresh, 3000)
    return () => { stop(); window.clearInterval(timer) }
  }, [cat, driverID, detail.name, running, vmSettingsKey, tzRequests])

  const updateTimezone = async (nextSetting: string) => {
    if (busy || displayBusyRef.current || !tzStatus) return
    const currentSetting = tzStatus.mode === 'off' ? 'off' : tzStatus.mode === 'custom' ? tzStatus.timezone : 'host'
    if (nextSetting === currentSetting) return
    if (await tzRequests.write(vmSettingsKey, () => api.SetVMTimezoneWithDriver(driverID, detail.name, nextSetting))) {
      onToast({ kind: 'ok', title: tr('guestTimezoneSaved') })
    }
  }

  useEffect(() => {
    let active = true
    setSmbios(null)
    setSmbiosErr('')
    setSmbiosReveal(false)
    setSmbiosApplied(false)
    if (!detail.has_opencore) return () => { active = false }
    api.GetVMSMBIOS(detail.name)
      .then((id) => { if (active) setSmbios(id) })
      .catch((e) => { if (active) setSmbiosErr(parseAppError(e).summary) })
    return () => { active = false }
  }, [detail.name, detail.has_opencore])

  const smbiosLocked = running || detail.state === 'suspended' || !!detail.suspend_info

  const handleGenerateSmbios = async (modelOverride?: string) => {
    setSmbiosModalErr('')
    setSmbiosBusy('generate')
    try {
      const generated = await api.GenerateVMSMBIOS(modelOverride ?? smbios?.model ?? '')
      setSmbiosDraft({
        model: smbios?.model || generated.model,
        serial: generated.serial,
        mlb: generated.mlb,
        uuid: generated.uuid,
        rom: smbios?.rom || '',
      })
    } catch (e) {
      setSmbiosModalErr(parseAppError(e).summary)
    } finally {
      setSmbiosBusy('')
    }
  }

  const openSmbiosRotate = () => {
    if (smbiosLocked) return
    setSmbiosModalErr('')
    setSmbiosApplied(false)
    setSmbiosOpen(true)
    void handleGenerateSmbios(smbios?.model ?? '')
  }

  const handleApplySmbios = async () => {
    if (smbiosLocked || smbiosBusy || !smbiosDraft) return
    setSmbiosModalErr('')
    setSmbiosBusy('apply')
    try {
      const updated = await api.ApplyVMSMBIOS(detail.name, {
        model: smbios?.model || smbiosDraft.model || '',
        serial: smbiosDraft.serial,
        mlb: smbiosDraft.mlb,
        uuid: smbiosDraft.uuid,
        rom: smbios?.rom || '',
      })
      setSmbios(updated)
      setSmbiosOpen(false)
      setSmbiosApplied(true)
    } catch (e) {
      setSmbiosModalErr(parseAppError(e).summary)
    } finally {
      setSmbiosBusy('')
    }
  }

  useEffect(() => {
    setKeymapState(keymapRequests.initial(detail.name))
  }, [detail.name, keymapRequests])

  useEffect(() => {
    if (cat !== 'input') return
    const { refresh, stop } = keymapRequests.watch(detail.name)
    void refresh()
    const timer = window.setInterval(refresh, 3000)
    return () => { stop(); window.clearInterval(timer) }
  }, [cat, detail.name, running, keymapRequests])

  const updateDriveShares = async (enabled: boolean, selected: string[]) => {
    if (driveBusyRef.current || !driveSettings) return
    driveBusyRef.current = true
    const vmName = detail.name
    setDriveBusy(true)
    setDriveErr('')
    try {
      const next = await api.SetVMDriveShareSettings(vmName, enabled, selected)
      if (activeVMNameRef.current === vmName) setDriveSettings(next)
    } catch (e) {
      if (activeVMNameRef.current === vmName) setDriveErr(parseAppError(e).summary)
    } finally {
      driveBusyRef.current = false
      setDriveBusy(false)
    }
  }

  const selectedDrives = () => (driveSettings?.drives ?? []).filter((d) => d.selected).map((d) => d.drive)

  const formatFolderIssue = (issue?: string) => {
    switch (issue) {
      case 'missing': return tr('folderShareIssueMissing')
      case 'volume_mismatch': return tr('folderShareIssueVolumeMismatch')
      case 'path_changed': return tr('folderShareIssuePathChanged')
      case 'overlap': return tr('folderShareIssueOverlap')
      case 'blocked': return tr('folderShareIssueBlocked')
      case 'not_found': return tr('folderShareIssueNotFound')
      case 'invalid_mode': return tr('folderShareIssueInvalidMode')
      case 'corrupt_config': return tr('folderShareIssueCorruptConfig')
      default: return ''
    }
  }

  const formatFolderError = (e: unknown) => {
    const summary = parseAppError(e).summary
    const match = summary.match(/shared folder:\s*(missing|volume_mismatch|path_changed|overlap|blocked|not_found|invalid_mode|corrupt_config)\b/i)
    if (match) return formatFolderIssue(match[1].toLowerCase())
    return summary
  }

  const runFolderOp = async (op: (vmName: string) => Promise<SharedFolderSettings | null>) => {
    if (folderBusyRef.current || !folderSettings) return
    const opSeq = ++folderOpSeqRef.current
    folderBusyRef.current = true
    const vmName = detail.name
    setFolderBusy(true)
    setFolderErr('')
    try {
      const next = await op(vmName)
      if (next && activeVMNameRef.current === vmName && folderOpSeqRef.current === opSeq) {
        setFolderSettings(next)
      }
    } catch (e) {
      if (activeVMNameRef.current === vmName && folderOpSeqRef.current === opSeq) {
        setFolderErr(formatFolderError(e))
      }
    } finally {
      if (folderOpSeqRef.current === opSeq) {
        folderBusyRef.current = false
        setFolderBusy(false)
      }
    }
  }

  const handleAddFolder = () => runFolderOp(async (vmName) => {
    const picked = await api.PickDirectory(tr('folderSharePickTitle'))
    if (!picked || activeVMNameRef.current !== vmName) return null
    return api.AddVMSharedFolder(vmName, picked)
  })

  const updateFolderMode = (folderID: string, mode: SharedFolderMode) =>
    runFolderOp((vmName) => api.SetVMSharedFolderMode(vmName, folderID, mode))

  const handleRemoveFolder = (folderID: string) =>
    runFolderOp((vmName) => api.RemoveVMSharedFolder(vmName, folderID))

  const numberedDisplay = (n: number) => tr('targetDisplayNumbered', { n })

  const displayErrorToast = (title: string, error: unknown) => {
    const parsed = parseAppError(error)
    onToast({
      kind: 'error',
      title,
      description: parsed.summary,
      errorCode: parsed.code,
      rawDetail: parsed.rawDetail,
      detailsLabel: tr('errRawDetailsToggle'),
      copyDetailsLabel: tr('errCopyDetails'),
    })
  }

  const handleTargetDisplayChange = async (nextValue: string) => {
    if (busy || displayBusyRef.current || tzRequests.isWriting(vmSettingsKey) || displayStatus === null) return
    const nextTarget = nextValue === PRIMARY_DISPLAY_OPT ? '' : nextValue
    const currentTarget = displayStatus.target_display ?? ''
    if (nextTarget.toLowerCase() === currentTarget.toLowerCase()) return

    const vmName = detail.name
    const opSeq = ++displayReqSeqRef.current
    displayBusyRef.current = true
    setDisplayBusy(true)
    setDisplayErr('')
    try {
      const next = await api.SetVMDisplayWithDriver(driverID, vmName, nextTarget)
      if (activeVMNameRef.current !== vmName || displayReqSeqRef.current !== opSeq) return
      setDisplayStatus(next)
      const chosenLabel = displayOptions.find((o) => o.value === nextValue)?.label
        ?? humanDisplayFallbackName(next.target_display, numberedDisplay)
      if (next.move_error) {
        displayErrorToast(tr('targetDisplayToastSaved', { display: chosenLabel }), next.move_error)
      } else {
        onToast({
          kind: 'ok',
          title: next.applied_live
            ? tr('targetDisplayToastMoved', { display: chosenLabel })
            : tr('targetDisplayToastSaved', { display: chosenLabel }),
        })
      }
    } catch (e) {
      if (activeVMNameRef.current !== vmName || displayReqSeqRef.current !== opSeq) return
      displayErrorToast(tr('targetDisplaySaveFailed'), e)
    } finally {
      if (displayReqSeqRef.current === opSeq) {
        displayBusyRef.current = false
        setDisplayBusy(false)
      }
    }
  }

  // Windows-wide, not staged with Save: one UAC prompt opens Windows' own
  // Performance Options, and the new choice shows after the host refresh.
  const [openingSched, setOpeningSched] = useState(false)
  const openScheduling = async () => {
    setOpeningSched(true)
    try {
      await api.OpenProcessorScheduling()
      onHostChanged?.()
    } catch (e) {
      setErr(parseAppError(e).summary)
    } finally {
      setOpeningSched(false)
    }
  }

  const handleSave = async () => {
    if (busy || displayBusyRef.current || tzRequests.isWriting(vmSettingsKey) || changed.length === 0 || localBlock) return
    setErr('')
    setIssues([])
    setBusy(true)
    try {
      const diff: SetOpts = { name: detail.name }
      for (const f of changed) (diff as unknown as Record<string, unknown>)[f] = form[f]
      const iss = await api.ValidateSet(diff)
      if (iss && iss.length > 0) {
        setIssues(iss)
        const first = iss.map((i) => FIELD_CAT[i.field as Field]).find(Boolean)
        if (first) setCat(first)
        return
      }
      await api.ApplyVMSettings(diff)
      onSaved()
    } catch (e) {
      setErr(parseAppError(e).summary)
    } finally {
      setBusy(false)
    }
  }

  const resetAll = () => {
    edited.current = false
    setForm(base)
    setIssues([])
    setCustomRes(false)
    setCustomLog(!!base.log_level && !(LOG_LEVELS as readonly string[]).includes(base.log_level))
  }

  const onKeyDown = (e: React.KeyboardEvent) => {
    if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 's') {
      e.preventDefault()
      void handleSave()
    }
  }

  const realGPUs = (host.gpus ?? []).filter((g) => g.kind !== 'virtual')
  const threads = Math.max(host.logical_cpus || 0, 1)
  const cpuRec = recommendedCPUs(host)
  const memRec = recommendedMemoryGB(host)
  const memSafe = memorySafeLimitGB(host)
  const memMax = Math.max(Math.floor((host.total_ram_gb || 16) * 0.85), memRec, 4)
  const memGB = Math.round(parseMemoryGB(form.memory) ?? memRec)

  // ── Pages ────────────────────────────────────────────────

  const detectedHostTZ = tzStatus?.host_timezone || host.timezone || ''
  const tzSelectedValue = tzStatus?.mode === 'custom' ? tzStatus.timezone : tzStatus?.mode
  const tzOptions = [
    { value: 'host', label: tr('guestTimezoneHost'), detail: detectedHostTZ || undefined },
    ...GUEST_TIMEZONE_PRESETS.map((p) => ({
      value: p.value,
      label: tr(p.labelKey),
      detail: p.detail,
    })),
    ...(tzStatus?.mode === 'custom' && tzStatus.timezone && !GUEST_TIMEZONE_PRESETS.some((p) => p.value === tzStatus.timezone)
      ? [{ value: tzStatus.timezone, label: tzStatus.timezone }]
      : []),
    { value: 'off', label: tr('guestTimezoneOff') },
  ]
  let tzDesc: React.ReactNode = tr('guestTimezoneDesc')
  let tzCommand = ''
  if (tzStatus) {
    const tzEffective = tzStatus.effective_timezone
    if (tzStatus.mode === 'off') {
      tzDesc = tr('guestTimezoneOffDesc')
    } else if (detail.guest_tools_disabled) {
      tzDesc = <span className="warn-text">{tr('gtStatusOffTip')}</span>
    } else if (!tzEffective) {
      tzDesc = <span className="warn-text">{tr('guestTimezoneHostUnknown')}</span>
    } else if (tzStatus.running && tzStatus.guest_connected) {
      const tzFailure = tzStatus.timezone_error
        ? <span className="warn-text">{tr('guestTimezoneApplyFailed', { tz: tzEffective })}</span>
        : null
      if (tzStatus.guest_agent_version < tzStatus.required_agent_version) {
        tzDesc = <span className="warn-text">{tr(detail.guest_tools_attached ? 'guestTimezoneUpgradeHint' : 'guestTimezoneUpgradeAttachHint', { version: tzStatus.required_agent_version })}</span>
        if (detail.guest_tools_attached) tzCommand = GUEST_TOOLS_INSTALL_CMD
      } else if (!tzStatus.helper_ready) {
        const hint = tr(detail.guest_tools_attached ? 'guestTimezoneApplyHint' : 'guestTimezoneApplyAttachHint')
        tzDesc = tzFailure ? <div className="stack-1">{tzFailure}<span>{hint}</span></div> : hint
        if (detail.guest_tools_attached) tzCommand = GUEST_TIMEZONE_APPLY_CMD
      } else if (tzFailure) {
        tzDesc = tzFailure
      } else if (tzStatus.guest_applied === tzEffective) {
        tzDesc = <span className="ok-text"><Check size={12} aria-hidden="true" />{tr('guestTimezoneSynced', { tz: tzEffective })}</span>
      } else {
        tzDesc = tr('guestTimezoneSyncing', { tz: tzEffective })
      }
    } else if (detail.guest_tools_attached) {
      tzCommand = GUEST_TOOLS_INSTALL_CMD
    }
  }

  const general = (
    <>
      <SetGroup title={tr('groupMacOS')}>
        <SetRow
          {...rowProps('guest_lang')}
          title={tr('guestLangShort')}
          desc={tr('guestLangSettingsHint')}
          control={
            <PopupSelect
              label={tr('guestLangShort')}
              value={form.guest_lang || 'en-US:0'}
              onChange={(guest_lang) => set({ guest_lang })}
              options={[
                ...guestLangOptions(locale),
                ...(form.guest_lang && !GUEST_LANG_PRESETS.some((p) => p.value === form.guest_lang)
                  ? [{ value: form.guest_lang, label: form.guest_lang }]
                  : []),
              ]}
            />
          }
        />
        <SetRow
          title={tr('guestTimezoneTitle')}
          desc={tzDesc}
          disabled={!tzStatus || tzBusy || displayBusy || busy}
          error={tzErr || undefined}
          control={
            <PopupSelect
              label={tr('guestTimezoneTitle')}
              value={tzSelectedValue}
              placeholder={tr('guestTimezoneLoading')}
              onChange={updateTimezone}
              options={tzOptions}
            />
          }
          block={tzCommand ? (
            <div className="cmd-line">
              <code>{tzCommand}</code>
              {onCopy && (
                <IconButton small label={tr('copy')} icon={<Copy size={14} />} onClick={() => onCopy(tzCommand)} />
              )}
            </div>
          ) : undefined}
        />
      </SetGroup>
      <SetGroup note={!detail.has_opencore ? tr('platformReadonly') : undefined}>
        <SetValue title={tr('vmName')} value={detail.name} />
        <SetValue title={tr('fieldKind')} value={detail.kind || '—'} />
        <SetValue title={tr('fieldCPUModel')} value={detail.cpu_model || '—'} mono />
        <SetValue title={tr('opencore')} value={detail.has_opencore ? tr('configured') : '—'} />
        <SetValue title={tr('fieldDir')} value={detail.directory} mono />
      </SetGroup>
      {detail.has_opencore && (
        <SetGroup title={tr('smbiosTitle')} note={tr('smbiosCheckHint')}>
          <SetRow
            title={tr('smbiosTitle')}
            desc={tr('smbiosDesc')}
            disabled={smbiosLocked}
            reason={tr('smbiosStopRequired')}
            control={
              <Button
                variant="secondary"
                icon={<Shuffle size={13} aria-hidden="true" />}
                disabled={smbiosLocked || !smbios}
                onClick={openSmbiosRotate}
              >
                {tr('smbiosRotateBtn')}
              </Button>
            }
          />
          {smbiosErr && <div className="notice notice-error" role="alert">{tr('smbiosLoadFailed')}: {smbiosErr}</div>}
          {smbiosApplied && <div className="notice" role="status">{tr('smbiosApplied')}</div>}
          {smbios && (
            <>
              <SetValue title={tr('smbiosModel')} value={smbios.model || '—'} mono />
              <SetValue
                title={tr('smbiosSerial')}
                mono
                value={
                  <span className="hstack">
                    <span>{smbiosReveal ? smbios.serial : maskIdentity(smbios.serial, 4, 4)}</span>
                    <IconButton
                      small
                      label={smbiosReveal ? tr('smbiosHide') : tr('smbiosShow')}
                      icon={smbiosReveal ? <EyeOff size={13} /> : <Eye size={13} />}
                      onClick={() => setSmbiosReveal((v) => !v)}
                    />
                    {onCopy && (
                      <IconButton
                        small
                        label={tr('smbiosCopySerial')}
                        icon={<Copy size={13} />}
                        onClick={() => onCopy(smbios.serial)}
                      />
                    )}
                  </span>
                }
              />
              <SetValue title={tr('smbiosMLB')} value={smbiosReveal ? smbios.mlb : maskIdentity(smbios.mlb, 4, 4)} mono />
              <SetValue title={tr('smbiosUUID')} value={smbiosReveal ? smbios.uuid : maskIdentity(smbios.uuid, 4, 4)} mono />
              {smbios.rom && <SetValue title={tr('smbiosROM')} value={smbiosReveal ? smbios.rom : maskIdentity(smbios.rom, 5, 5)} mono />}
            </>
          )}
        </SetGroup>
      )}
      {renderVMPluginGroup('collaboration')}
    </>
  )

  const irqMode = parseKernelIrqchip(form.extra_args)
  const cpuOver = (form.cpus ?? 0) > threads - 2 && threads > 2
  const memOver = memGB > memSafe
  const compute = (
    <>
      <SetGroup title={tr('factCPU')}>
        <SetRow
          {...rowProps('cpus')}
          title={tr('vcpus')}
          desc={cpuOver ? <span className="warn-text">{tr('cpuOverHint')}</span> : tr('cpuRecHint', { rec: cpuRec, n: threads })}
          block={
            <RangeField
              label={tr('vcpus')}
              value={form.cpus ?? cpuRec}
              min={1}
              max={threads}
              unit={tr('coresUnit')}
              onChange={(cpus) => set({ cpus })}
              recommend={[Math.min(4, cpuRec), cpuRec]}
              warnFrom={threads > 2 ? threads - 1 : undefined}
              marks={[1, 2, 4, 6, 8, 12, 16, 24, 32, 48, 64].concat(threads).map((n) => ({ value: n, label: String(n) }))}
            />
          }
        />
        {onOpenAffinity && (
          <SetRow
            title={tr('affinityTitle')}
            desc={affinityStatus ? `${formatAffinitySummary(locale, affinityStatus)} · ${tr('affinityRowDesc')}` : tr('affinityRowDesc')}
            control={
              <Button variant="secondary" icon={<Cpu size={13} aria-hidden="true" />} onClick={onOpenAffinity}>
                {tr('affinityConfigure')}
              </Button>
            }
          />
        )}
      </SetGroup>
      <SetGroup title={tr('factMemory')}>
        <SetRow
          {...rowProps('memory')}
          title={tr('guestMemory')}
          desc={memOver
            ? <span className="warn-text">{tr('memOverHint')}</span>
            : host.commit_avail_gb > 0
              ? tr('memCommitHint', { avail: host.commit_avail_gb.toFixed(1), rec: memRec })
              : tr('memRecHint', { rec: memRec, n: host.total_ram_gb.toFixed(0) })}
          block={
            <RangeField
              label={tr('guestMemory')}
              value={memGB}
              min={2}
              max={memMax}
              unit="GB"
              onChange={(gb) => set({ memory: `${gb}G` })}
              recommend={[Math.min(4, memRec), memRec]}
              warnFrom={memSafe + 1}
              marks={MEMORY_MARKS.concat(memMax).map((n) => ({ value: n, label: String(n) }))}
            />
          }
        />
      </SetGroup>
      <SetGroup title={tr('groupPerformance')}>
        <SetRow
          {...rowProps('extra_args')}
          dirty={parseKernelIrqchip(form.extra_args) !== parseKernelIrqchip(base.extra_args)}
          onReset={() => set({ extra_args: applyKernelIrqchip(form.extra_args, parseKernelIrqchip(base.extra_args)) })}
          error={undefined}
          field={undefined}
          title={tr('kernelIrqchipLabel')}
          desc={<span className={irqOpt?.detail?.startsWith('0x') ? 'warn-text' : undefined}>{kernelIrqchipHint(locale, irqOpt)}</span>}
          control={
            <Segmented
              label={tr('kernelIrqchipLabel')}
              value={irqMode}
              onChange={(mode) => set({ extra_args: applyKernelIrqchip(form.extra_args, mode) })}
              options={[
                { value: 'auto', label: tr('kernelIrqchipAuto') },
                { value: 'on', label: tr('kernelIrqchipOn'), disabled: !irqOpt?.supported },
                { value: 'off', label: tr('kernelIrqchipOff') },
              ]}
            />
          }
        />
        <SetRow
          {...rowProps('nested_virt')}
          title={tr('nestedVirtLabel')}
          desc={tr(nestedVirtAvailable ? 'nestedVirtDesc' : 'nestedVirtUnavailable')}
          error={detail.nested_virt_invalid && !dirty('nested_virt') ? tr('nestedVirtInvalid') : issueOf('nested_virt')}
          control={<Switch label={tr('nestedVirtLabel')} checked={!!form.nested_virt} disabled={!nestedVirtAvailable && !form.nested_virt} onChange={(nested_virt) => set({ nested_virt })} />}
        />
        <SetRow
          title={tr('optSchedTitle')}
          desc={
            host.processor_scheduling === 'background'
              ? tr('optSchedNowBackground')
              : host.processor_scheduling
                ? <span className="warn-text">{tr('optSchedNowPrograms')}</span>
                : tr('optSchedSub')
          }
          control={<Button variant="secondary" busy={openingSched} onClick={openScheduling}>{tr('optSchedOpen')}</Button>}
        />
      </SetGroup>
    </>
  )

  const gpuOptions = [
    {
      value: 'auto',
      title: tr('gpuAutoTitle'),
      sub: host.recommended_gpu ? tr('gpuAutoSub', { name: shortGPUName(host.recommended_gpu.name) }) : tr('gpuAutoOption'),
    },
    ...realGPUs.map((g) => ({
      value: gpuOptionValue(g, realGPUs),
      title: shortGPUName(g.name),
      sub: [
        g.kind === 'discrete' ? tr('gpuKindDiscrete') : g.kind === 'integrated' ? tr('gpuKindIntegrated') : '',
        g.compat === 'unsupported' ? tr('gpuCompatUnsupported') : g.compat === 'warn' ? tr('gpuCompatWarn') : '',
      ]
        .filter(Boolean)
        .join(' · ') || undefined,
    })),
  ]
  if (form.gpu && form.gpu !== 'auto' && !gpuOptions.some((o) => normPath(o.value) === normPath(form.gpu))) {
    gpuOptions.push({ value: form.gpu, title: form.gpu.split(/[\\/]/).pop() || form.gpu, sub: tr('gpuCustomIcd') })
  }
  const selectedGPU = findGPU(host, form.gpu)
  const selectedGPUHint = gpuCompatHint(locale, selectedGPU)
  const vgpu = form.graphics !== 'vmware-svga'
  const targetDisp = activeTargetDisplay
  const hidpiAdvice = hostDisplayAdvice(displayProfile, tr, presets)
  const resValue = customRes ? CUSTOM : activePresets.find((p) => same('resolution', p.resolution, form.resolution))?.resolution
  const toggleBorderless = (borderless: boolean) => {
    const targetPresets = borderless ? fsPresets : presets
    if (!customRes && !targetPresets.some((p) => canKeepDisplayPreset(p, form.resolution, borderless))) {
      const nextRes = borderless
        ? (targetDisp && targetDisp.width > 0 && targetDisp.height > 0
          ? `${targetDisp.width}x${targetDisp.height}`
          : targetPresets[0]?.resolution ?? form.resolution)
        : recommendedResolution(displayProfile)
      set({ borderless, resolution: nextRes })
      return
    }
    set({ borderless })
  }
  const displayOptions = useMemo(() => {
    const opts: Array<{ value: string; label: string; detail?: string }> = [
      {
        value: PRIMARY_DISPLAY_OPT,
        label: tr('targetDisplayPrimaryDefault'),
      },
      ...connectedDisplays
        .filter((d): d is DisplayInfo & { name: string } => Boolean(d.name?.trim()))
        .map((d, idx) => ({
          value: d.name,
          label: humanDisplayTitle(d, idx + 1, numberedDisplay),
          detail: humanDisplayMeta(d, d.primary ? tr('hostDisplayPrimary') : undefined),
        })),
    ]
    const savedTarget = displayStatus?.target_display?.trim()
    if (savedTarget && displayStatus?.fallback_to_primary) {
      if (!opts.some((o) => o.value.toLowerCase() === savedTarget.toLowerCase())) {
        opts.push({
          value: savedTarget,
          label: humanDisplayFallbackName(savedTarget, numberedDisplay),
          detail: tr('targetDisplayDisconnectedOption'),
        })
      }
    }
    return opts
  }, [connectedDisplays, displayStatus?.fallback_to_primary, displayStatus?.target_display, locale])
  const selectedDisplayValue = useMemo(() => {
    const saved = displayStatus?.target_display?.trim()
    if (!saved) return PRIMARY_DISPLAY_OPT
    return displayOptions.find((o) => o.value.toLowerCase() === saved.toLowerCase())?.value ?? saved
  }, [displayOptions, displayStatus?.target_display])
  const targetDisplayDesc = displayStatus?.fallback_to_primary && displayStatus.target_display
    ? (
      <span className="warn-text">
        {tr('targetDisplayFallbackHint', {
          name: humanDisplayFallbackName(displayStatus.target_display, numberedDisplay),
        })}
      </span>
    )
    : connectedDisplays.length === 0
      ? tr('targetDisplayNoneHint')
      : connectedDisplays.length === 1
        ? tr('targetDisplaySingleHint')
        : tr(running ? 'targetDisplayRunningHint' : 'targetDisplayStoppedHint')
  const activeTargetDisplayTitle = useMemo(() => {
    if (!activeTargetDisplay) return ''
    const idx = connectedDisplays.findIndex((d) => d === activeTargetDisplay || (d.name && activeTargetDisplay.name && d.name.toLowerCase() === activeTargetDisplay.name.toLowerCase()))
    return humanDisplayTitle(activeTargetDisplay, idx >= 0 ? idx + 1 : 1, numberedDisplay)
  }, [activeTargetDisplay, connectedDisplays, locale])
  const resArt = (r: string) => {
    const m = /^(\d+)\s*[x×]\s*(\d+)$/i.exec(r)
    return m ? <ScreenArt w={Number(m[1])} h={Number(m[2])} /> : <ScreenArt w={16} h={10} />
  }
  const display = (
    <>
      <SetGroup title={tr('groupGraphics')}>
        <SetRow
          {...rowProps('graphics')}
          title={tr('graphicsBackend')}
          desc={vgpu ? tr('graphicsReimsDesc') : tr('graphicsSvgaDesc')}
          disabled={running}
          reason={tr('graphicsRunningReason')}
          control={
            <Segmented
              label={tr('graphicsBackend')}
              value={form.graphics}
              onChange={(graphics) => set({ graphics })}
              options={[
                { value: 'reims-vgpu', label: tr('graphicsReimsShort') },
                { value: 'vmware-svga', label: tr('graphicsSvgaShort') },
              ]}
            />
          }
        />
        <SetRow
          {...rowProps('gpu')}
          title={tr('gpuSelect')}
          desc={
            realGPUs.length === 0 ? (
              <span className="warn-text">{tr('gpuUnavailableHint')}</span>
            ) : selectedGPUHint ? (
              <span className="warn-text">
                {selectedGPUHint}
                {!running && vgpu && (
                  <>
                    {' '}
                    <button
                      type="button"
                      className="link-btn"
                      onClick={() => set({ graphics: 'vmware-svga' })}
                    >
                      {tr('gpuSwitchSvga')}
                    </button>
                  </>
                )}
              </span>
            ) : undefined
          }
          disabled={!vgpu}
          reason={tr('gpuSvgaReason')}
          block={<OptionCards label={tr('gpuSelect')} value={gpuOptions.find((o) => normPath(o.value) === normPath(form.gpu))?.value} onChange={(gpu) => set({ gpu })} options={gpuOptions} />}
        />
      </SetGroup>
      <SetGroup title={tr('displayGroup')}>
        <SetRow
          title={tr('targetDisplayTitle')}
          desc={targetDisplayDesc}
          error={displayErr || undefined}
          disabled={busy || displayBusy || displayStatus === null || (connectedDisplays.length === 0 && !displayStatus.target_display)}
          control={
            <PopupSelect
              label={tr('targetDisplayTitle')}
              value={selectedDisplayValue}
              onChange={(v) => void handleTargetDisplayChange(v)}
              options={displayOptions}
            />
          }
        />
        <SetRow
          {...rowProps('borderless')}
          title={tr('fullscreenLaunch')}
          desc={form.borderless ? tr('fullscreenDecoupledHint') : tr('fullscreenLaunchHint')}
          control={<Switch label={tr('fullscreenLaunch')} checked={!!form.borderless} onChange={toggleBorderless} />}
        />
        <SetRow
          {...rowProps('resolution')}
          error={issueOf('resolution') ?? (resBad ? tr('resInvalid') : undefined)}
          title={tr('resolution')}
          desc={hostDisplayDesc(host, tr, activeTargetDisplay, (d) =>
            tr('targetDisplayHint', {
              name: activeTargetDisplayTitle,
              w: d.width,
              h: d.height,
              scale: d.scale_pct || 100,
            }),
          )}
          block={
            <>
              <OptionCards
                label={tr('resolution')}
                value={resValue}
                onChange={(v) => {
                  if (v === CUSTOM) { setCustomRes(true); return }
                  setCustomRes(false)
                  set({ resolution: v })
                }}
                options={[
                  ...activePresets.map((p) => ({
                    value: p.resolution,
                    title: p.label,
                    sub: p.hidpi ? hidpiLooksLike(p.resolution, tr) : undefined,
                    art: resArt(p.resolution),
                    badges: [
                      p.hidpi ? tr('hidpiPresetBadge') : '',
                      p.scaleBadge ?? '',
                      p.native ? tr('resNativeBadge') : '',
                      p.scaleToFit ? tr('resScaleToFitWindow') : '',
                      p.recommended ? tr('recommendedBadge') : '',
                    ].filter(Boolean),
                  })),
                  { value: CUSTOM, title: tr('resCustom'), sub: tr('resCustomSub'), art: <span className="screen-art custom" aria-hidden="true" /> },
                ]}
              />
              {customRes && (
                <input
                  className="input rg-p-input mono res-input"
                  aria-label={tr('resolution')}
                  placeholder={form.borderless ? '5120x2880' : '2560x1600'}
                  autoFocus
                  value={form.resolution ?? ''}
                  onChange={(e) => set({ resolution: e.target.value })}
                />
              )}
              {!form.borderless && hidpiAdvice && <div className="srow-desc res-advice">{hidpiAdvice}</div>}
            </>
          }
        />
        <SetRow
          {...rowProps('displays')}
          title={tr('displays')}
          desc={connectedDisplays.length > 1 ? tr('multiDisplayHint', { n: connectedDisplays.length }) : undefined}
          control={
            <Segmented
              label={tr('displays')}
              value={form.displays ?? 1}
              onChange={(displays) => set({ displays })}
              options={[1, 2, 3, 4].map((n) => ({ value: n, label: String(n) }))}
            />
          }
        />
      </SetGroup>
    </>
  )

  const handleResizeDisk = async () => {
    if (running || diskOpBusy || !resizeInput.trim()) return
    const vmName = detail.name
    setErr('')
    setDiskOpBusy('resize')
    try {
      const res = await api.ResizeVMDiskWithDriver(driverID, vmName, resizeInput.trim())
      if (activeVMNameRef.current === vmName) {
        setResizeResult(res)
      }
      onDiskChanged?.()
    } catch (e) {
      if (activeVMNameRef.current === vmName) {
        setErr(parseAppError(e).summary)
      }
    } finally {
      setDiskOpBusy('')
    }
  }

  const isQcow2 = !stats?.disk_format || stats.disk_format === 'qcow2'
  const diskRewriteBaseReason = running ? tr('stopBeforeDiskOp')
    : (stats?.disk_snapshot_count ?? 0) > 0 ? tr('diskRewriteSnapshots')
    : (stats?.disk_backing_depth ?? 0) > 0 ? tr('diskRewriteOverlay')
    : !isQcow2 ? tr('diskCompactQcow2Only')
    : undefined
  const compactRowReason = diskRewriteBaseReason ?? (diskOpBusy && diskOpBusy !== 'compact' ? tr('diskRewriteBusy') : undefined)
  const optimizeRowReason = diskRewriteBaseReason ?? (diskOpBusy && diskOpBusy !== 'optimize' ? tr('diskRewriteBusy') : undefined)

  const handleCompactDisk = async (optimize: boolean) => {
    if (diskRewriteBaseReason || diskOpBusy) return
    const vmName = detail.name
    setErr('')
    setDiskOpBusy(optimize ? 'optimize' : 'compact')
    try {
      if (optimize) {
        const res = await api.OptimizeVMDiskWithDriver(driverID, vmName)
        if (activeVMNameRef.current === vmName) {
          setOptimizeResult(res)
          setCompactResult(null)
        }
      } else {
        const res = await api.CompactVMDiskWithDriver(driverID, vmName)
        if (activeVMNameRef.current === vmName) {
          setCompactResult(res)
        }
      }
      onDiskChanged?.()
    } catch (e) {
      if (activeVMNameRef.current === vmName) {
        setErr(parseAppError(e).summary)
      }
    } finally {
      setDiskOpBusy('')
    }
  }

  const handleDefender = async (copy: boolean) => {
    setErr('')
    try {
      if (copy) {
        const command = await api.GetDefenderExclusionCommand()
        if (command) onCopy?.(command)
      } else {
        await api.OpenWindowsSecurityExclusions()
      }
    } catch (e) {
      setErr(parseAppError(e).summary)
    }
  }

  const extendedL2 = stats?.disk_extended_l2 || optimizeResult?.extended_l2_enabled
  const diskControllerDesc = detail.has_installer
    ? tr('diskControllerInstallHint')
    : form.disk_controller === 'virtio'
      ? tr('diskControllerVirtioHint')
      : form.disk_controller === 'nvme'
        ? tr('diskControllerNvmeReadyHint')
        : tr('diskControllerNvmeHint')

  const storage = (
    <>
      <SetGroup title={tr('catStorage')}>
        <SetValue title={tr('fieldDisk')} value={detail.disk} mono />
        {stats && stats.disk_virtual_bytes > 0 && (
          <SetValue
            title={tr('factDisk')}
            value={tr('diskUsageSummary', {
              actual: formatBytes(stats.disk_actual_bytes, locale),
              virtual: formatBytes(stats.disk_virtual_bytes, locale),
            })}
          />
        )}
        {stats && ((stats.disk_backing_depth ?? 0) >= 2 || stats.disk_backing_broken) && (
          <SetValue
            title={tr('factBackingChain')}
            value={
              stats.disk_backing_broken
                ? tr('diagBackingChainBroken', { depth: stats.disk_backing_depth ?? 1 })
                : tr('diagBackingChainWarn', { depth: stats.disk_backing_depth ?? 2 })
            }
          />
        )}
        <SetRow
          {...rowProps('disk_controller')}
          title={tr('diskController')}
          desc={diskControllerDesc}
          disabled={detail.has_installer}
          reason={tr('diskControllerWarn')}
          control={
            <Segmented
              label={tr('diskController')}
              value={form.disk_controller}
              onChange={(disk_controller) => set({ disk_controller })}
              options={[
                { value: 'ahci', label: 'SATA' },
                { value: 'nvme', label: 'NVMe' },
                { value: 'virtio', label: 'VirtIO' },
              ]}
            />
          }
        />
        <SetRow
          title={tr('diskResizeTitle')}
          desc={tr('diskResizeDesc')}
          disabled={running}
          reason={tr('stopBeforeDiskOp')}
          block={
            <div className="stack-2">
              <div className="hstack">
                <div className="presets">
                  {['+32G', '+64G', '+128G', '256G', '512G'].map((v) => (
                    <button
                      key={v}
                      type="button"
                      className="preset"
                      aria-pressed={resizeInput === v}
                      disabled={running || !!diskOpBusy}
                      onClick={() => setResizeInput(v)}
                    >
                      {v}
                    </button>
                  ))}
                </div>
              </div>
              <div className="hstack">
                <input
                  className="input rg-p-input mono input-compact"
                  aria-label={tr('diskResizeTitle')}
                  value={resizeInput}
                  spellCheck={false}
                  autoComplete="off"
                  disabled={running || !!diskOpBusy}
                  onChange={(e) => setResizeInput(e.target.value)}
                  placeholder="+64G / 256G"
                />
                <Button
                  variant="secondary"
                  busy={diskOpBusy === 'resize'}
                  disabled={running || !!diskOpBusy || !resizeInput.trim()}
                  onClick={handleResizeDisk}
                >
                  {tr('diskResizeAction')}
                </Button>
              </div>
              {resizeResult && (
                <div className="notice">
                  <div>{tr('diskResizeDone', { size: formatBytes(resizeResult.new_virtual_bytes, locale) })}</div>
                  <div className="cmd-line cmd-line-spaced">
                    <code>{resizeResult.guest_expand_cmd}</code>
                    {onCopy && (
                      <IconButton small label={tr('copy')} icon={<Copy size={14} />} onClick={() => onCopy(resizeResult.guest_expand_cmd)} />
                    )}
                  </div>
                </div>
              )}
            </div>
          }
        />
        <SetRow
          title={tr('diskCompactTitle')}
          desc={compactResult
            ? compactResult.reclaimed_bytes > 0
              ? tr('diskCompactDone', {
                before: formatBytes(compactResult.before_bytes, locale),
                after: formatBytes(compactResult.after_bytes, locale),
                reclaimed: formatBytes(compactResult.reclaimed_bytes, locale),
              })
              : tr('diskCompactNoGain')
            : tr('diskCompactDesc')}
          disabled={!!compactRowReason}
          reason={compactRowReason}
          control={
            <Button
              variant="secondary"
              busy={diskOpBusy === 'compact'}
              disabled={!!compactRowReason || !!diskOpBusy}
              onClick={() => handleCompactDisk(false)}
            >
              {tr('diskCompactAction')}
            </Button>
          }
        />
        <SetRow
          title={tr('diskOptimizeTitle')}
          desc={optimizeResult ? tr('diskOptimizeDone', {
            before: formatBytes(optimizeResult.before_bytes, locale),
            after: formatBytes(optimizeResult.after_bytes, locale),
            reclaimed: formatBytes(optimizeResult.reclaimed_bytes, locale),
            status: tr(extendedL2 ? 'diskOptimizeEnabled' : 'diskOptimizeInactive'),
          }) : tr(extendedL2 ? 'diskOptimizeEnabled' : 'diskOptimizeDesc')}
          disabled={!extendedL2 && !!optimizeRowReason}
          reason={extendedL2 ? undefined : optimizeRowReason}
          control={extendedL2 ? undefined : (
            <Button variant="secondary" busy={diskOpBusy === 'optimize'} disabled={!!optimizeRowReason || !!diskOpBusy} onClick={() => handleCompactDisk(true)}>
              {tr('diskOptimizeAction')}
            </Button>
          )}
        />
        {host.defender_realtime_active && (
          <SetRow
            title={tr('defenderExclusionTitle')}
            desc={tr('defenderExclusionDesc', { path: host.data_root })}
            control={
              <div className="hstack">
                <Button variant="secondary" onClick={() => handleDefender(false)}>{tr('defenderOpenSecurity')}</Button>
                {onCopy && <Button variant="secondary" onClick={() => handleDefender(true)}>{tr('defenderCopyCommand')}</Button>}
              </div>
            }
          />
        )}
      </SetGroup>
      <SetGroup title={tr('driveShareTitle')} note={tr('driveShareReadOnly')}>
        <SetRow
          title={tr('driveShareMaster')}
          desc={tr('driveShareMasterDesc')}
          control={
            <Switch
              label={tr('driveShareMaster')}
              checked={!!driveSettings?.enabled}
              disabled={!driveSettings || driveBusy || !!detail.guest_tools_disabled}
              onChange={(enabled) => void updateDriveShares(enabled, selectedDrives())}
            />
          }
        />
        {detail.guest_tools_disabled && <div className="notice">{tr('gtStatusOffTip')}</div>}
        {driveErr && <div className="notice" role="alert">{driveErr}</div>}
        {driveSettings?.enabled && selectedDrives().length > 0 &&
          gtConnected &&
          gtAgentVersion > 0 &&
          gtAgentVersion < driveSettings.required_agent_version && (
            <div className="notice">{tr('driveShareNeedsTools', { version: driveSettings.required_agent_version })}</div>
          )}
        {/* Drives are only worth choosing once sharing is on. */}
        {driveSettings?.enabled && driveSettings.drives.map((drive) => {
          const title = `Windows (${drive.drive}:)`
          return (
            <SetRow
              key={drive.drive}
              title={title}
              desc={drive.system ? <span className="warn-text">{tr('driveShareSystem')}</span> : undefined}
              disabled={driveBusy || !!detail.guest_tools_disabled}
              control={
                <Switch
                  label={title}
                  checked={drive.selected}
                  disabled={driveBusy}
                  onChange={(enabled) => {
                    const next = selectedDrives().filter((letter) => letter !== drive.drive)
                    if (enabled) next.push(drive.drive)
                    void updateDriveShares(driveSettings?.enabled ?? false, next)
                  }}
                />
              }
            />
          )
        })}
        {driveSettings && driveSettings.drives.length === 0 && (
          <SetValue title={tr('driveShareTitle')} value={tr('driveShareNoDrives')} />
        )}
      </SetGroup>
      <SetGroup title={tr('folderShareTitle')} note={tr('folderShareNote')}>
        <SetRow
          title={tr('folderShareAddTitle')}
          desc={tr('folderShareDesc')}
          disabled={folderBusy || !!detail.guest_tools_disabled}
          control={
            <Button
              variant="secondary"
              icon={<FolderPlus size={14} aria-hidden="true" />}
              busy={folderBusy}
              disabled={!folderSettings || folderBusy || !!detail.guest_tools_disabled}
              onClick={() => void handleAddFolder()}
            >
              {tr('folderShareAdd')}
            </Button>
          }
        />
        {folderErr && <div className="notice" role="alert">{folderErr}</div>}
        {folderSettings &&
          folderSettings.folders.some((f) => f.enabled && f.available) &&
          gtConnected &&
          gtAgentVersion > 0 &&
          gtAgentVersion < folderSettings.required_agent_version && (
            <div className="notice">{tr('folderShareNeedsTools', { version: folderSettings.required_agent_version })}</div>
          )}
        {folderSettings && folderSettings.folders.length === 0 && (
          <SetValue title={tr('folderShareListTitle')} value={tr('folderShareEmpty')} />
        )}
        {folderSettings?.folders.map((folder) => {
          const mode: SharedFolderMode = !folder.enabled ? 'disabled' : folder.writable ? 'rw' : 'ro'
          const activeMode: SharedFolderMode | undefined = folder.available ? mode : (!folder.enabled ? 'disabled' : undefined)
          const issueText = !folder.available ? formatFolderIssue(folder.issue) : ''
          return (
            <SetRow
              key={folder.id}
              title={folder.name}
              desc={
                <>
                  <code className="inline-code folder-path" title={folder.host_path}>{folder.host_path}</code>
                  {issueText && <div className="warn-text">{issueText}</div>}
                  {!issueText && folder.enabled && folder.writable && (
                    <div className="warn-text">{tr('folderShareWritableWarn')}</div>
                  )}
                </>
              }
              disabled={folderBusy || !!detail.guest_tools_disabled}
              control={
                <div className="hstack">
                  <Segmented<SharedFolderMode>
                    label={folder.name}
                    value={activeMode}
                    options={[
                      { value: 'disabled', label: tr('folderShareModeDisabled') },
                      { value: 'ro', label: tr('folderShareModeRO'), disabled: !folder.available },
                      { value: 'rw', label: tr('folderShareModeRW'), disabled: !folder.available },
                    ]}
                    onChange={(nextMode) => {
                      if (nextMode === activeMode) return
                      if (nextMode === 'rw') {
                        setConfirmRWFolder(folder)
                        return
                      }
                      void updateFolderMode(folder.id, nextMode)
                    }}
                  />
                  <IconButton
                    small
                    label={tr('folderShareRemove')}
                    icon={<Trash2 size={13} />}
                    disabled={folderBusy || !!detail.guest_tools_disabled}
                    onClick={() => void handleRemoveFolder(folder.id)}
                  />
                </div>
              }
            />
          )
        })}
      </SetGroup>
      <VMNetworkSettings name={detail.name} locale={locale} running={running} disabled={busy} stagedDirty={changed.length > 0} onBusy={setBusy} onSaved={onSaved} />
      <SetGroup>
        <SetRow
          {...rowProps('ssh_port')}
          title={tr('sshForward')}
          desc={sshOn ? <code className="inline-code">{sshCommand(form.ssh_port ?? 0)}</code> : tr('sshOffDesc')}
          disabled={!form.network}
          reason={tr(detail.network_mode === 'bridge' ? 'sshNeedsNAT' : 'sshNeedsNetwork')}
          control={
            <div className="hstack">
              {sshOn && (
                <NumberField label={tr('sshPort')} value={form.ssh_port ?? 0} min={1} max={65535} onChange={(ssh_port) => set({ ssh_port })} />
              )}
              <Switch
                label={tr('sshForward')}
                checked={sshOn}
                onChange={(on) => set({ ssh_port: on ? (base.ssh_port || 2222) : 0 })}
              />
            </div>
          }
        />
      </SetGroup>
    </>
  )

  const hostAudio = host.audio
  const audioOutSummary = hostAudio
    ? hostAudio.output_count > 0
      ? `${hostAudio.output_count}${hostAudio.output_devices?.length ? ` · ${hostAudio.output_devices.slice(0, 2).join(', ')}` : ''}`
      : tr('hostAudioMissingOut')
    : '—'
  const audioInSummary = hostAudio
    ? hostAudio.input_count > 0
      ? `${hostAudio.input_count}${hostAudio.input_devices?.length ? ` · ${hostAudio.input_devices.slice(0, 2).join(', ')}` : ''}`
      : tr('hostAudioMissingIn')
    : '—'

  const input = (
    <>
      <SetGroup title={tr('catInput')}>
        <SetRow
          {...rowProps('capture')}
          title={tr('captureInput')}
          desc={tr('captureInputHint')}
          control={<Switch label={tr('captureInput')} checked={!!form.capture} onChange={(capture) => set({ capture })} />}
        />
      </SetGroup>
      <SetGroup title={tr('keymapGroupTitle')} note={tr('keymapGroupNote')}>
        {keymapErr && <div className="notice notice-error" role="alert">{keymapErr}</div>}
        {keymap && <>
          <SetRow title={tr('keymapPresetTitle')} disabled={keymapBusy}
            desc={keymap.preset === 'off' && !keymap.capture_host_shortcuts ? undefined
              : !keymap.input_service_available ? tr('keymapInputServiceRequired')
              : !keymap.running ? tr('keymapStopped')
              : keymap.needs_guest_tools && !keymap.guest_connected ? tr('keymapWaiting')
              : keymap.needs_guest_tools && (keymap.guest_agent_version ?? 0) < keymap.required_agent_version
                ? tr('keymapUpgrade', { version: keymap.required_agent_version })
                : keymap.needs_guest_tools && !keymap.guest_keymap_active ? tr('keymapPending')
                : tr(keymap.hook_active ? 'keymapRunning' : 'keymapInactive')}
            control={<Segmented<VMKeymapPreset> label={tr('keymapPresetTitle')} value={keymap.preset}
              options={[{ value: 'off', label: tr('keymapPresetOff') }, { value: 'win_to_cmd', label: tr('keymapPresetWinToCmd') }, { value: 'swap_alt_win', label: tr('keymapPresetSwapAltWin') }, { value: 'custom', label: tr('keymapPresetCustom') }]}
              onChange={(preset) => {
                const request = keymapPresetUpdate(keymap, preset)
                if (request) void keymapRequests.write(detail.name, request)
              }} />}
          />
          <SetRow title={tr('keymapCaptureHostShortcutsTitle')} desc={tr('keymapCaptureHostShortcutsDesc')} disabled={keymapBusy}
            control={<Switch label={tr('keymapCaptureHostShortcutsTitle')} checked={keymap.capture_host_shortcuts}
              onChange={(capture_host_shortcuts) => { void keymapRequests.write(detail.name, keymapUpdate(keymap, { capture_host_shortcuts })) }} />}
          />
          {keymap.preset === 'custom' && ([
            ['lwin', 'keymapHostLwin'],
            ['rwin', 'keymapHostRwin'],
            ['lalt', 'keymapHostLalt'],
            ['ralt', 'keymapHostRalt'],
            ['lctrl', 'keymapHostLctrl'],
            ['rctrl', 'keymapHostRctrl'],
            ['capslock', 'keymapHostCapslock'],
          ] as const satisfies readonly (readonly [VMKeymapHostModifier, I18nKey])[]).map(([modifier, label]) => (
            <SetRow key={modifier} title={tr(label)} disabled={keymapBusy}
              control={<PopupSelect<VMKeymapGuestModifier> label={tr(label)} value={keymap.bindings[modifier] ?? 'default'}
                options={[
                  { value: 'default', label: tr('keymapGuestDefault') },
                  { value: 'lcmd', label: tr('keymapGuestLcmd') },
                  { value: 'rcmd', label: tr('keymapGuestRcmd') },
                  { value: 'lopt', label: tr('keymapGuestLopt') },
                  { value: 'ropt', label: tr('keymapGuestRopt') },
                  { value: 'lctrl', label: tr('keymapGuestLctrl') },
                  { value: 'rctrl', label: tr('keymapGuestRctrl') },
                  { value: 'esc', label: tr('keymapGuestEsc') },
                  { value: 'disabled', label: tr('keymapGuestDisabled') },
                ]}
                onChange={(target) => { void keymapRequests.write(detail.name, keymapUpdate(keymap, { bindings: { [modifier]: target } })) }} />}
            />
          ))}
        </>}
      </SetGroup>
      {renderVMPluginGroup('keyboard')}
      <SetGroup title={tr('catAudio')} note={tr('audioTroubleshootNote')}>
        <SetRow
          {...rowProps('audio')}
          title={tr('enableAudio')}
          desc={tr('audioDesc')}
          control={<Switch label={tr('enableAudio')} checked={!!form.audio} onChange={(audio) => set({ audio })} />}
        />
        <SetRow
          {...rowProps('audio_backend')}
          title={tr('audioBackendTitle')}
          desc={tr('audioBackendDesc')}
          disabled={!form.audio}
          reason={tr('audioDisabledReason')}
          control={
            <Segmented
              label={tr('audioBackendTitle')}
              value={form.audio_backend || 'auto'}
              onChange={(audio_backend) => set({ audio_backend })}
              options={[
                { value: 'auto', label: tr('audioBackendAuto') },
                { value: 'dsound', label: tr('audioBackendDsound') },
                { value: 'none', label: tr('audioBackendNone') },
                // A backend set elsewhere (`reims-ctl set --audio-backend wav`) still shows as chosen.
                ...(['auto', 'dsound', 'none'].includes(form.audio_backend || 'auto') ? [] : [{ value: form.audio_backend as string, label: form.audio_backend as string }]),
              ]}
            />
          }
        />
        {hostAudio && (
          <>
            <SetValue title={tr('hostAudioOutput')} value={audioOutSummary} />
            <SetValue title={tr('hostAudioInput')} value={audioInSummary} />
          </>
        )}
      </SetGroup>
    </>
  )

  const advanced = (
    <>
      <SetGroup title={tr('catLogs')}>
        <SetRow
          {...rowProps('logs')}
          title={tr('enableLogs')}
          control={<Switch label={tr('enableLogs')} checked={!!form.logs} onChange={(logs) => set({ logs })} />}
        />
        <SetRow
          {...rowProps('log_level')}
          title={tr('logLevel')}
          desc={tr('logLevelDesc')}
          block={
            <div className="stack-2">
              <Segmented
                label={tr('logLevel')}
                value={customLog ? CUSTOM : (form.log_level || 'info')}
                onChange={(v) => {
                  if (v === CUSTOM) { setCustomLog(true); return }
                  setCustomLog(false)
                  set({ log_level: v })
                }}
                options={[...LOG_LEVELS.map((l) => ({ value: l as string, label: l })), { value: CUSTOM, label: tr('logLevelCustom') }]}
              />
              {customLog && (
                <input
                  className="input rg-p-input mono"
                  aria-label={tr('logLevel')}
                  placeholder="info,reims=debug"
                  value={form.log_level ?? ''}
                  onChange={(e) => set({ log_level: e.target.value })}
                />
              )}
            </div>
          }
        />
      </SetGroup>
      <SetGroup title={tr('groupQemu')}>
        <SetRow
          {...rowProps('stop_timeout')}
          title={tr('stopTimeout')}
          desc={tr('stopTimeoutHint')}
          control={<NumberField label={tr('stopTimeout')} value={form.stop_timeout ?? 90} min={0} max={3600} unit={tr('secondsUnit')} onChange={(stop_timeout) => set({ stop_timeout })} />}
        />
        <SetRow
          {...rowProps('extra_args')}
          title={tr('extraArgs')}
          desc={tr('extraArgsDesc')}
          block={<input className="input rg-p-input mono" aria-label={tr('extraArgs')} value={form.extra_args ?? ''} onChange={(e) => set({ extra_args: e.target.value })} />}
        />
      </SetGroup>
    </>
  )

  const pages: Record<Cat, React.ReactNode> = { general, compute, display, storage, input, advanced }

  return (
    <>
      <Modal
        className="settings-dialog"
        title={tr('settingsTitle', { name: detail.name })}
        subtitle={`${tr(running ? 'state_running' : 'state_stopped')} · ${tr('appliesNextStart')}`}
        closeLabel={tr('close')}
        dismissable={!busy && !displayBusy && !tzBusy && !confirmRWFolder}
        onClose={onClose}
      >
      <div className="settings-split" onKeyDown={onKeyDown}>
        <nav className="settings-nav" aria-label={tr('settings')}>
          {CATS.map((c) => {
            const n = changedIn(c.id)
            const bad = issueIn(c.id)
            const Icon = c.icon
            return (
              <button
                key={c.id}
                type="button"
                className="nav-item rg-p-nav-item"
                aria-current={cat === c.id ? 'page' : undefined}
                onClick={() => setCat(c.id)}
              >
                <span className={`nav-icon-badge nav-icon-cat-${c.id}`} aria-hidden="true"><Icon size={14} /></span>
                <span className="nav-label">{tr(c.label)}</span>
                {bad
                  ? <CircleAlert size={14} className="nav-issue" aria-label={tr('navHasIssue')} />
                  : n > 0 && <span className="nav-count" aria-label={tr('pendingChanges', { n })}>{n}</span>}
              </button>
            )
          })}
        </nav>

        <div className="settings-pane" ref={pane}>
          <h2 className="settings-pane-title">{tr(CATS.find((c) => c.id === cat)!.label)}</h2>
          {err && <div className="notice notice-error">{err}</div>}
          {strayIssues.length > 0 && (
            <div className="notice notice-error">
              <ul>{strayIssues.map((i) => <li key={i.field + i.code}>{i.message}</li>)}</ul>
            </div>
          )}
          <div key={cat} className="pane-anim">{pages[cat]}</div>
        </div>
      </div>

      <div className="dialog-foot">
        <span className="foot-status" aria-live="polite">
          {changed.length > 0
            ? <><span className="dirty-dot" aria-hidden="true" />{tr('pendingChanges', { n: changed.length })}</>
            : <span className="muted">{tr('noChanges')}</span>}
          {changed.length > 0 && (
            <button type="button" className="link-btn" disabled={busy} onClick={resetAll}>{tr('resetAll')}</button>
          )}
        </span>
        <span className="hstack">
          <Button variant="ghost" disabled={busy || displayBusy || tzBusy} onClick={onClose}>{tr('cancel')}</Button>
          <Button variant="primary" busy={busy} disabled={displayBusy || tzBusy || changed.length === 0 || localBlock} onClick={handleSave} title="Ctrl+S">
            {tr('save')}
          </Button>
        </span>
      </div>
      {smbiosOpen && (
        <Modal
          title={tr('smbiosDialogTitle')}
          subtitle={tr('smbiosDialogSub')}
          closeLabel={tr('close')}
          dismissable={smbiosBusy !== 'apply'}
          onClose={() => setSmbiosOpen(false)}
        >
          <div className="dialog-body">
            <div className="notice">
              <span className="warn-text">{tr('smbiosWarning')}</span>
            </div>
            <div className="hstack">
              <Button
                variant="secondary"
                icon={<Shuffle size={13} aria-hidden="true" />}
                busy={smbiosBusy === 'generate'}
                disabled={smbiosBusy === 'apply'}
                onClick={() => void handleGenerateSmbios(smbios?.model ?? '')}
              >
                {tr('smbiosGenerate')}
              </Button>
              {onCopy && smbiosDraft?.serial && (
                <Button
                  variant="ghost"
                  icon={<Copy size={13} aria-hidden="true" />}
                  disabled={!!smbiosBusy}
                  onClick={() => onCopy(smbiosDraft.serial)}
                >
                  {tr('smbiosCopySerial')}
                </Button>
              )}
            </div>
            <label className="field">
              <span className="field-label">{tr('smbiosSerial')}</span>
              <input
                className="input rg-p-input mono"
                spellCheck={false}
                autoComplete="off"
                maxLength={12}
                disabled={!!smbiosBusy}
                value={smbiosDraft?.serial ?? ''}
                onChange={(e) => setSmbiosDraft((prev) => ({
                  model: prev?.model ?? smbios?.model ?? '',
                  serial: e.target.value.toUpperCase(),
                  mlb: prev?.mlb ?? '',
                  uuid: prev?.uuid ?? '',
                  rom: prev?.rom ?? smbios?.rom ?? '',
                }))}
              />
            </label>
            <label className="field">
              <span className="field-label">{tr('smbiosMLB')}</span>
              <input
                className="input rg-p-input mono"
                spellCheck={false}
                autoComplete="off"
                maxLength={17}
                disabled={!!smbiosBusy}
                value={smbiosDraft?.mlb ?? ''}
                onChange={(e) => setSmbiosDraft((prev) => ({
                  model: prev?.model ?? smbios?.model ?? '',
                  serial: prev?.serial ?? '',
                  mlb: e.target.value.toUpperCase(),
                  uuid: prev?.uuid ?? '',
                  rom: prev?.rom ?? smbios?.rom ?? '',
                }))}
              />
            </label>
            <label className="field">
              <span className="field-label">{tr('smbiosUUID')}</span>
              <input
                className="input rg-p-input mono"
                spellCheck={false}
                autoComplete="off"
                maxLength={36}
                disabled={!!smbiosBusy}
                value={smbiosDraft?.uuid ?? ''}
                onChange={(e) => setSmbiosDraft((prev) => ({
                  model: prev?.model ?? smbios?.model ?? '',
                  serial: prev?.serial ?? '',
                  mlb: prev?.mlb ?? '',
                  uuid: e.target.value.toUpperCase(),
                  rom: prev?.rom ?? smbios?.rom ?? '',
                }))}
              />
            </label>
            {smbios?.rom && (
              <div className="srow-desc">
                {tr('smbiosROM')}: <code className="inline-code">{smbios.rom}</code>
              </div>
            )}
            <div className="srow-desc">{tr('smbiosCheckHint')}</div>
            {smbiosModalErr && <div className="notice notice-error" role="alert">{smbiosModalErr}</div>}
          </div>
          <div className="dialog-foot">
            <span />
            <span className="hstack">
              <Button variant="ghost" disabled={smbiosBusy === 'apply'} onClick={() => setSmbiosOpen(false)}>
                {tr('cancel')}
              </Button>
              <Button
                variant="primary"
                busy={smbiosBusy === 'apply'}
                disabled={smbiosLocked || smbiosBusy === 'generate' || !smbiosDraft?.serial.trim() || !smbiosDraft?.mlb.trim() || !smbiosDraft?.uuid.trim()}
                onClick={() => void handleApplySmbios()}
              >
                {tr('smbiosApply')}
              </Button>
            </span>
          </div>
        </Modal>
      )}
    </Modal>
    {confirmRWFolder && (
      <Alert.Root open onOpenChange={(open) => { if (!open) setConfirmRWFolder(null) }}>
        <Alert.Portal>
          <Alert.Overlay className="overlay" />
          <Alert.Content className="dialog rg-p-dialog sm" data-tone="neutral">
            <div className="dialog-body">
              <Alert.Title className="dialog-title">{tr('folderShareConfirmRWTitle')}</Alert.Title>
              <Alert.Description className="dialog-desc">
                {tr('folderShareConfirmRWDesc', { name: confirmRWFolder.name, path: confirmRWFolder.host_path })}
              </Alert.Description>
            </div>
            <div className="dialog-foot">
              <Alert.Cancel asChild>
                <button type="button" className="btn rg-p-button">{tr('cancel')}</button>
              </Alert.Cancel>
              <Alert.Action asChild>
                <button
                  type="button"
                  className="btn rg-p-button btn-primary"
                  onClick={() => {
                    const target = confirmRWFolder
                    setConfirmRWFolder(null)
                    void updateFolderMode(target.id, 'rw')
                  }}
                >
                  {tr('folderShareConfirmRWAction')}
                </button>
              </Alert.Action>
            </div>
          </Alert.Content>
        </Alert.Portal>
      </Alert.Root>
    )}
    </>
  )
}
