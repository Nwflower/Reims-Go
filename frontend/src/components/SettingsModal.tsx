import { CircleAlert, Cpu, HardDrive, Info, Keyboard, LucideIcon, Monitor, Wrench } from 'lucide-react'
import React, { useEffect, useMemo, useRef, useState } from 'react'
import '../i18n/domains/settings.gen'
import '../i18n/domains/vm.gen'
import { I18nKey, parseAppError, t } from '../i18n'
import {
  countChangedSettingsFields,
  deriveSettingsResolutionState,
  isImmediateAspectLockOnlySave,
} from '../lib/displayResolution'
import { commitSettingsSaveOutcome } from '../lib/vmSettingsFlow'
import { GUEST_LANG_PRESETS, guestLangOptions } from '../lib/format'
import { shortcut, isShortcut } from '../lib/shortcuts'
import { hostCapabilities } from '../lib/hostCapabilities'
import { findOptimization } from '../lib/optimizations'
import { useVMStats } from '../lib/vmStats'
import {
  DiskCache,
  HostReport,
  Locale,
  Optimization,
  SetOpts,
  VMAffinityStatus,
  VMDetail,
  VMStats,
} from '../types'
import { Button } from '../ui/controls'
import { Modal } from '../ui/dialog'
import { PopupSelect, SetGroup, SetRow, SetValue } from '../ui/settings'
import type { ToastInput } from '../ui/toast'
import { api } from '../wails'
import { ComputeSettingsPane } from './vmSettings/ComputeSettingsPane'
import { DisplaySettingsPane } from './vmSettings/DisplaySettingsPane'
import { useDiskMaintenance } from './vmSettings/disk'
import { useVMPluginSettings, VMPluginGroup } from './vmSettings/plugins'
import { useDriveShares, useSharedFolders, WritableFolderDialog } from './vmSettings/sharing'
import { SMBIOSDialog, SMBIOSSection, useSMBIOS } from './vmSettings/smbios'
import {
  AdvancedSettingsPane,
  InputAudioSettingsPane,
  StorageSettingsPane,
} from './vmSettings/StorageInputAdvancedPanes'
import { normPath, useVMHardwareForm } from './vmSettings/useVMHardwareForm'
import { useTargetDisplay } from './vmSettings/targetDisplay'
import { GuestTimezoneRow, useGuestTimezone } from './vmSettings/timezone'

type Cat = 'general' | 'compute' | 'display' | 'storage' | 'input' | 'advanced'

const CATS: { id: Cat; label: I18nKey; icon: LucideIcon; hasLiveControls?: boolean }[] = [
  { id: 'general', label: 'catGeneral', icon: Info, hasLiveControls: true },
  { id: 'compute', label: 'catCompute', icon: Cpu, hasLiveControls: true },
  { id: 'display', label: 'catGraphics', icon: Monitor, hasLiveControls: true },
  { id: 'storage', label: 'catStorageNet', icon: HardDrive, hasLiveControls: true },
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
  auto_resolution: 'display',
  displays: 'display',
  borderless: 'display',
  lock_aspect_ratio: 'display',
  disk_controller: 'storage',
  disk_cache: 'storage',
  network: 'storage',
  wireless: 'storage',
  ssh_port: 'storage',
  capture: 'input',
  trackpad: 'input',
  audio: 'input',
  audio_backend: 'input',
  logs: 'advanced',
  log_level: 'advanced',
  stop_timeout: 'advanced',
  extra_args: 'advanced',
}
const FIELDS = Object.keys(FIELD_CAT) as Field[]
const LOG_LEVELS = ['error', 'warn', 'info', 'debug', 'trace'] as const

function baseline(detail: VMDetail, host: HostReport): SetOpts {
  const icd = (host.gpus ?? []).find((g) => normPath(g.vulkan_icd) === normPath(detail.gpu))?.vulkan_icd
  return {
    name: detail.name,
    cpus: detail.cpus,
    memory: detail.memory,
    nested_virt: detail.nested_virt,
    graphics: detail.graphics,
    displays: detail.displays || 1,
    disk_controller: detail.disk_controller,
    disk_cache: (detail.disk_cache as DiskCache) || 'default',
    resolution: detail.resolution,
    auto_resolution: !!detail.auto_resolution,
    borderless: detail.borderless,
    lock_aspect_ratio: !!detail.lock_aspect_ratio,
    ...(detail.capture_supported ? { capture: detail.capture } : {}),
    gpu: icd ?? (detail.gpu || 'auto'),
    logs: detail.logs,
    log_level: detail.log_level,
    audio: detail.audio,
    audio_backend: detail.audio_backend || 'auto',
    trackpad: !!detail.trackpad,
    wireless: !!detail.wireless,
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
  diskCacheSupported?: boolean
  aspectLockSupported?: boolean
  fyrunEngine?: boolean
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
  onSaved: (immediate?: boolean) => void
}

export const SettingsModal: React.FC<Props> = ({
  locale,
  detail,
  driverID,
  stats,
  host,
  fixedModeSupported = false,
  diskCacheSupported = false,
  aspectLockSupported = false,
  fyrunEngine = false,
  optimizations,
  running,
  onCopy,
  onDiskChanged,
  onOpenAffinity,
  affinityVersion = 0,
  onHostChanged,
  onToast,
  onClose,
  onSaved,
}) => {
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  const irqOpt = findOptimization(optimizations, 'kernel_irqchip')
  const base = useMemo(() => baseline(detail, host), [detail, host])

  const [cat, setCat] = useState<Cat>('compute')
  const vmIdentity = `${driverID}:${detail.name}`
  const {
    form, set, dirty, changed, changedCount, touchedFieldsRef, issues,
    busy, setBusy, submit, resetField, resetForm,
  } = useVMHardwareForm(vmIdentity, base, FIELDS)
  const [err, setErr] = useState('')
  const [affinityStatus, setAffinityStatus] = useState<VMAffinityStatus | null>(null)
  const [openingSched, setOpeningSched] = useState(false)
  const [forceCustomRes, setCustomRes] = useState(false)
  const [customLog, setCustomLog] = useState(!!form.log_level && !(LOG_LEVELS as readonly string[]).includes(form.log_level))

  const liveStats = useVMStats(driverID, detail.name, running) ?? stats
  const toolsConnected = liveStats?.guest_tools_connected ?? detail.guest_tools_connected ?? false
  const toolsVersion = toolsConnected ? liveStats?.guest_tools_agent_version ?? detail.guest_tools_agent_version ?? 0 : 0

  const drives = useDriveShares(detail.name)
  const folders = useSharedFolders(detail.name, locale)
  const smbios = useSMBIOS(detail, running)
  const plugins = useVMPluginSettings(`${driverID}:${detail.name}`, setErr)
  const disk = useDiskMaintenance({ locale, driverID, vm: detail.name, diskPath: detail.disk, running, stats, onError: setErr, onDiskChanged })
  const timezone = useGuestTimezone(driverID, detail.name, running, cat === 'general')
  const display = useTargetDisplay({
    locale,
    driverID,
    vm: detail.name,
    running,
    host,
    shown: cat === 'display',
    onToast,
    isBlocked: () => busy || timezone.isWriting(),
  })

  const { displayBusy, displayProfile } = display
  const tzBusy = timezone.tzBusy
  const pane = useRef<HTMLDivElement>(null)

  const resState = deriveSettingsResolutionState({ form, displayProfile, fixedModeSupported, forceCustomRes })
  const { resBad } = resState

  useEffect(() => { setErr('') }, [vmIdentity])

  useEffect(() => {
    const touched = touchedFieldsRef.current
    if (!touched.has('resolution') && !touched.has('auto_resolution')) setCustomRes(false)
    if (!touched.has('log_level')) setCustomLog(!!base.log_level && !(LOG_LEVELS as readonly string[]).includes(base.log_level))
  }, [base, vmIdentity, touchedFieldsRef])

  const reset = (f: Field) => () => {
    resetField(f)
    if (f === 'resolution' || f === 'auto_resolution' || f === 'borderless') setCustomRes(false)
    if (f === 'log_level') setCustomLog(!!base.log_level && !(LOG_LEVELS as readonly string[]).includes(base.log_level))
  }

  const changedIn = (c: Cat) => countChangedSettingsFields(changed.filter((f) => FIELD_CAT[f] === c))
  const issueOf = (f: Field) => issues.find((i) => i.field === f)?.message
  const issueIn = (c: Cat) => issues.some((i) => FIELD_CAT[i.field as Field] === c) || (c === 'display' && resBad)
  const strayIssues = issues.filter((i) => !(i.field in FIELD_CAT))
  const localBlock = resBad

  const rowProps = (f: Field) => ({
    field: f,
    dirty: dirty(f),
    onReset: reset(f),
    resetLabel: tr('resetField'),
    error: issueOf(f),
  })

  useEffect(() => {
    if (issues.length === 0) return
    const el = pane.current?.querySelector<HTMLElement>('[data-error]')
    el?.scrollIntoView({ block: 'nearest', behavior: 'smooth' })
  }, [issues, cat])

  const affinitySupported = hostCapabilities(host).cpu_affinity
  useEffect(() => {
    if (!affinitySupported) return
    let active = true
    api.GetVMAffinity(driverID, detail.name)
      .then((st) => { if (active) setAffinityStatus(st) })
      .catch((e) => console.warn('[settings] GetVMAffinity failed:', e))
    return () => { active = false }
  }, [driverID, detail.name, running, affinityVersion, affinitySupported])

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
    if (busy || display.isBusy() || timezone.isWriting() || !changedCount || localBlock) return
    setErr('')
    const result = await submit()
    if (!result) return
    if (result.kind === 'invalid') {
      const first = result.issues.map((i) => FIELD_CAT[i.field as Field]).find(Boolean)
      if (first) setCat(first)
      return
    }
    if (result.kind === 'error') {
      setErr(parseAppError(result.error).summary)
      return
    }
    const immediate = isImmediateAspectLockOnlySave({
      changedFields: changed,
      running,
      nativeActive: detail.native_window_aspect_lock,
    })
    commitSettingsSaveOutcome({
      stale: result.stale,
      running,
      immediate,
      toastTitle: tr(running && !immediate ? 'toastSavedNextStart' : 'toastSaved'),
      onToast,
      onHostChanged,
      onSaved,
    })
  }

  const resetAll = () => {
    resetForm()
    setCustomRes(false)
    setCustomLog(!!base.log_level && !(LOG_LEVELS as readonly string[]).includes(base.log_level))
  }

  const onKeyDown = (e: React.KeyboardEvent) => {
    if (isShortcut(e.nativeEvent) && e.key.toLowerCase() === 's') {
      e.preventDefault()
      void handleSave()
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
        <GuestTimezoneRow
          locale={locale}
          detail={detail}
          hostTimezone={host.timezone}
          state={timezone}
          disabled={displayBusy || busy}
          isBlocked={() => busy || display.isBusy()}
          onToast={onToast}
          onCopy={onCopy}
        />
      </SetGroup>
      <SetGroup note={!detail.has_opencore ? tr('platformReadonly') : undefined}>
        <SetValue title={tr('vmName')} value={detail.name} />
        <SetValue title={tr('fieldKind')} value={detail.kind || '—'} />
        <SetValue title={tr('fieldCPUModel')} value={detail.cpu_model || '—'} mono />
        <SetValue title={tr('opencore')} value={detail.has_opencore ? tr('configured') : '—'} />
        <SetValue title={tr('fieldDir')} value={detail.directory} mono />
      </SetGroup>
      {detail.has_opencore && <SMBIOSSection locale={locale} state={smbios} onCopy={onCopy} />}
      <VMPluginGroup locale={locale} group="collaboration" state={plugins} />
    </>
  )

  const pages: Record<Cat, React.ReactNode> = {
    general,
    compute: (
      <ComputeSettingsPane
        locale={locale} host={host} detail={detail} form={form} base={base}
        irqOpt={irqOpt} affinityStatus={affinityStatus} openingSched={openingSched}
        onOpenAffinity={affinitySupported ? onOpenAffinity : undefined} onOpenScheduling={() => void openScheduling()}
        dirty={dirty} issueOf={issueOf} rowProps={rowProps} set={set}
      />
    ),
    display: (
      <DisplaySettingsPane
        locale={locale} host={host} detail={detail} form={form} base={base}
        running={running} busy={busy} aspectLockSupported={aspectLockSupported}
        fyrunEngine={fyrunEngine}
        display={display} forceCustomRes={forceCustomRes} setCustomRes={setCustomRes}
        resState={resState} dirty={dirty} reset={reset} issueOf={issueOf} rowProps={rowProps} set={set}
      />
    ),
    storage: (
      <StorageSettingsPane
        locale={locale} host={host} detail={detail} stats={stats} form={form} base={base}
        running={running} busy={busy} changedCount={changed.length} diskCacheSupported={diskCacheSupported}
        fyrunEngine={fyrunEngine}
        toolsVersion={toolsVersion} disk={disk} drives={drives} folders={folders}
        dirty={dirty} reset={reset} issueOf={issueOf} rowProps={rowProps} set={set}
        setBusy={setBusy} setErr={setErr} onCopy={onCopy} onSaved={() => onSaved()} onDevicesChanged={onDiskChanged}
      />
    ),
    input: (
      <InputAudioSettingsPane
        locale={locale} host={host} detail={detail} form={form} fyrunEngine={fyrunEngine}
        plugins={plugins} rowProps={rowProps} set={set}
      />
    ),
    advanced: (
      <AdvancedSettingsPane
        locale={locale} form={form} fyrunEngine={fyrunEngine} customLog={customLog} setCustomLog={setCustomLog}
        rowProps={rowProps} set={set}
      />
    ),
  }

  const activeCat = CATS.find((c) => c.id === cat)!
  const scopeLabel = running && activeCat.hasLiveControls
    ? `${tr('effectImmediate')} · ${tr('effectNextStart')}`
    : tr('effectNextStart')

  return (
    <>
      <Modal
        className="settings-dialog"
        title={tr('settingsTitle', { name: detail.name })}
        subtitle={`${tr('inspectorAdvancedEntry')} · ${tr(running ? 'state_running' : 'state_stopped')}`}
        closeLabel={tr('close')}
        dismissable={!busy && !displayBusy && !tzBusy && !folders.confirmRWFolder}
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
            <div className="settings-pane-head">
              <h2 className="settings-pane-title">{tr(activeCat.label)}</h2>
              <span className="settings-effect-pill">{scopeLabel}</span>
            </div>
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
            {changedCount > 0
              ? <><span className="dirty-dot" aria-hidden="true" />{tr('pendingChanges', { n: changedCount })}</>
              : <span className="muted">{tr('noChanges')}</span>}
            {changedCount > 0 && (
              <button type="button" className="link-btn" disabled={busy} onClick={resetAll}>{tr('resetAll')}</button>
            )}
          </span>
          <span className="hstack">
            <Button variant="ghost" disabled={busy || displayBusy || tzBusy} onClick={onClose}>{tr('cancel')}</Button>
            <Button variant="primary" busy={busy} disabled={displayBusy || tzBusy || changed.length === 0 || localBlock} onClick={handleSave} title={shortcut('S')}>
              {tr('save')}
            </Button>
          </span>
        </div>
        {smbios.smbiosOpen && <SMBIOSDialog locale={locale} state={smbios} onCopy={onCopy} />}
      </Modal>
      <WritableFolderDialog locale={locale} state={folders} />
    </>
  )
}
