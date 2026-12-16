import { CircuitBoard, Cpu, Download, ExternalLink, LoaderCircle, PackagePlus, Pause, RefreshCw } from 'lucide-react'
import React, { useEffect, useState } from 'react'
import '../i18n/domains/wizard.gen'
import { I18nKey, t } from '../i18n'
import { describeRuntimeStatus, runtimePackages } from '../lib/runtimeStatus'
import { GOLDEN_GATE_RUNTIME_KIND, hasGoldenGateRuntime, hasStambhaRuntime, STAMBHA_RUNTIME_KIND } from '../lib/endpoints'
import { taskDetail } from '../lib/tasks'
import { InstalledRuntime, Locale, RemoteRuntime, Task } from '../types'
import { Button, IconButton } from '../ui/controls'
import { Segmented, Switch } from '../ui/settings'
import { api } from '../wails'

interface Props {
  locale: Locale
  channel: 'stable' | 'alpha'
  installed: InstalledRuntime[]
  task: Task | null
  onChannel: (alpha: boolean) => void
  onInstall: (commit: string) => void
  onActivate: (commit: string) => Promise<void>
  onCancel: (taskId: string) => void
  onLatestCommit?: (commit: string) => void
}

const gb = (b: number) => (b >= 1e9 ? `${(b / 1e9).toFixed(1)} GB` : `${Math.ceil(b / 1e6)} MB`)

export function formatQemuVersion(raw?: string): string {
  if (!raw) return ''
  const cleaned = raw.replace(/^QEMU emulator version\s*/i, 'QEMU ').trim()
  const m = /^(.*?)\s*\[(.+)\]$/.exec(cleaned)
  return m ? `${m[1].trim()} · ${m[2].trim()}` : cleaned
}

const armRelease = 'https://github.com/Nwflower/Reims-Go/releases/tag/arm-preview-v0.2.16-arm.1'
const ggRelease = 'https://github.com/tqmane/reims-golden-gate/releases'

interface ArmProps {
  locale: Locale
  installed: InstalledRuntime[]
  onImport: () => void
  importing?: boolean
  onError: (title: string, error: unknown) => void
  deleteControl?: (ref: string) => React.ReactNode
}

export function ArmRuntime({ locale, installed, onImport, importing, onError, deleteControl }: ArmProps) {
  const tr = (key: I18nKey) => t(locale, key)
  const packages = installed.filter((rt) => rt.kind === STAMBHA_RUNTIME_KIND && !rt.bundled_with)
  const ready = hasStambhaRuntime(packages)
  const getRuntime = () => api.OpenURL(armRelease).catch((e) => onError(tr('failGeneric'), e))
  return (
    <section className="list runtime-card runtime-arm" aria-label={tr('armRuntimeLabel')}>
      <div className="row runtime-heading">
        <span className="runtime-arch-icon" aria-hidden="true"><CircuitBoard size={19} /></span>
        <div className="row-main">
          <div className="row-title">
            <h3>{tr('armRuntimeLabel')}</h3>
            {!packages.length && <span className="badge rg-p-badge">{tr('armRuntimeMissing')}</span>}
          </div>
          {!ready && <div className="row-sub">{tr('armRuntimeHelp')}</div>}
        </div>
        <div className="row-right">
          {!ready && (
            <Button variant="ghost" icon={<ExternalLink size={14} aria-hidden="true" />} onClick={getRuntime}>
              {tr('armRuntimeGet')}
            </Button>
          )}
          <Button variant="secondary" icon={<PackagePlus size={14} aria-hidden="true" />} busy={importing} onClick={onImport}>
            {tr('armRuntimeImport')}
          </Button>
        </div>
      </div>
      {packages.map((rt) => {
        const compatible = hasStambhaRuntime([rt])
        const name = rt.commit.replace(/^stambha-arm64-preview\.(\d+)$/, 'Stambha Preview $1')
        return (
          <div className="row" key={rt.commit}>
            <div className="row-main">
              <div className="row-title" title={rt.commit}>
                {name === rt.commit ? rt.manifest.name || rt.commit : name}
                {!compatible && <span className="badge rg-p-badge badge-warn">{tr('armRuntimeIncompatible')}</span>}
              </div>
              {rt.manifest.qemu_version && <div className="row-sub">{formatQemuVersion(rt.manifest.qemu_version)}</div>}
            </div>
            {deleteControl && <div className="row-right">{deleteControl(STAMBHA_RUNTIME_KIND + '/' + rt.commit)}</div>}
          </div>
        )
      })}
    </section>
  )
}

interface GoldenGateProps {
  locale: Locale
  installed: InstalledRuntime[]
  task: Task | null
  onInstall: () => void
  onCancel: (taskId: string) => void
  onError: (title: string, error: unknown) => void
  deleteControl?: (ref: string) => React.ReactNode
}

export function GoldenGateRuntime({ locale, installed, task, onInstall, onCancel, onError, deleteControl }: GoldenGateProps) {
  const tr = (key: I18nKey) => t(locale, key)
  const packages = installed.filter((rt) => rt.kind === GOLDEN_GATE_RUNTIME_KIND && !rt.bundled_with)
  const ready = hasGoldenGateRuntime(packages)
  const running = task?.status === 'running'
  const getRuntime = () => api.OpenURL(ggRelease).catch((e) => onError(tr('failGeneric'), e))
  return (
    <section className="list runtime-card runtime-arm" aria-label={tr('ggRuntimeLabel')}>
      <div className="row runtime-heading">
        <span className="runtime-arch-icon" aria-hidden="true"><Cpu size={19} /></span>
        <div className="row-main">
          <div className="row-title">
            <h3>{tr('ggRuntimeLabel')}</h3>
            {!ready && <span className="badge rg-p-badge">{tr('armRuntimeMissing')}</span>}
            {ready && <span className="badge rg-p-badge badge-ok">{tr('ggRuntimeInstalledBadge')}</span>}
            <span className="badge rg-p-badge">{tr('ggRuntimeBetaBadge')}</span>
          </div>
          {running && task ? (
            <div className="row-sub task-inline">
              <LoaderCircle size={14} className="spin" aria-hidden="true" />
              {task.percent >= 0 && (
                <span className="progress rg-p-progress" aria-hidden="true">
                  <span className="progress-fill" style={{ transform: `scaleX(${Math.max(0, Math.min(1, task.percent / 100))})` }} />
                </span>
              )}
              <span>{task.percent >= 0 ? `${Math.floor(task.percent)}%` : ''} {taskDetail(task)}</span>
            </div>
          ) : !ready && <div className="row-sub">{tr('ggRuntimeHelp')}</div>}
        </div>
        {running && task?.cancelable ? (
          <div className="row-right">
            <IconButton label={tr('pauseDownload')} icon={<Pause size={16} />} onClick={() => onCancel(task.id)} />
          </div>
        ) : !ready && (
          <div className="row-right">
            <Button variant="ghost" icon={<ExternalLink size={14} aria-hidden="true" />} onClick={getRuntime}>
              {tr('ggRuntimeGet')}
            </Button>
            <Button variant="primary" icon={<Download size={14} aria-hidden="true" />} onClick={onInstall}>
              {tr('ggRuntimeInstall')}
            </Button>
          </div>
        )}
      </div>
      {packages.map((rt) => (
        <div className="row" key={rt.commit}>
          <div className="row-main">
            <div className="row-title" title={rt.commit}>{rt.manifest.name || rt.commit}</div>
            {rt.manifest.qemu_version && <div className="row-sub">{formatQemuVersion(rt.manifest.qemu_version)}</div>}
          </div>
          {deleteControl && <div className="row-right">{deleteControl(GOLDEN_GATE_RUNTIME_KIND + '/' + rt.commit)}</div>}
        </div>
      ))}
    </section>
  )
}

interface ModeProps {
  locale: Locale
  provider: InstalledRuntime
  legacy: InstalledRuntime
  onActivate: (commit: string) => Promise<void>
}

export function RuntimeGraphicsModes({ locale, provider, legacy, onActivate }: ModeProps) {
  const [saving, setSaving] = useState(false)
  const selected = provider.active ? provider.commit : legacy.active ? legacy.commit : undefined
  return <Segmented
    label={t(locale, 'runtimeGraphicsMode')}
    value={selected}
    options={[
      { value: provider.commit, label: t(locale, 'runtimeStandardGraphics'), disabled: saving },
      { value: legacy.commit, label: t(locale, 'runtimeLegacyGraphicsMode'), disabled: saving },
    ]}
    onChange={async (value) => {
      setSaving(true)
      try { await onActivate(value) } finally { setSaving(false) }
    }}
  />
}

/**
 * The runtime rows: the active runtime and whether it is current (or, with
 * none installed, the newest release to install), then the alpha switch.
 */
export const RuntimeOnline: React.FC<Props> = ({ locale, channel, installed, task, onChannel, onInstall, onActivate, onCancel, onLatestCommit }) => {
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  const [remote, setRemote] = useState<RemoteRuntime[] | null>(null)
  const [error, setError] = useState('')
  const [reload, setReload] = useState(0)

  useEffect(() => {
    let live = true
    setRemote(null)
    setError('')
    api.ListRemoteRuntimes()
      .then((list) => { if (live) setRemote(list ?? []) })
      .catch((e) => { if (live) setError(String(e).replace(/^Error:\s*/, '')) })
    return () => { live = false }
  }, [channel, task?.status === 'done', reload])

  const latest = remote?.[0]
  const { active, latestCommit, activeIsLatest, updatable, switchRecommended } = describeRuntimeStatus(installed, latest)
  const qemuVersion = formatQemuVersion(active?.manifest.qemu_version)
  const activePackage = active && runtimePackages(installed).find(({ runtime, legacy }) => legacy && runtime.commit === (active.bundled_with || active.commit))
  const running = task?.status === 'running'

  useEffect(() => {
    onLatestCommit?.(latestCommit)
  }, [latestCommit, onLatestCommit])

  let sub: React.ReactNode
  if (running && task) {
    sub = (
      <div className="row-sub task-inline">
        <LoaderCircle size={14} className="spin" aria-hidden="true" />
        {task.percent >= 0 && (
          <span className="progress rg-p-progress" aria-hidden="true">
            <span className="progress-fill" style={{ transform: `scaleX(${Math.max(0, Math.min(1, task.percent / 100))})` }} />
          </span>
        )}
        <span>{task.percent >= 0 ? `${Math.floor(task.percent)}%` : ''} {taskDetail(task)}</span>
      </div>
    )
  } else if (switchRecommended && active && latest) {
    sub = (
      <div className="row-sub">
        {[qemuVersion, tr('runtimeRecommendLatest', { v: latest.commit })].filter(Boolean).join(' · ')}
      </div>
    )
  } else if (active && !updatable) {
    sub = qemuVersion && <div className="row-sub">{qemuVersion}</div>
  } else if (error) {
    const isRateLimit = /rate limit|HTTP 403|HTTP 429/i.test(error)
    const msg = isRateLimit ? tr('runtimeLookupRateLimit') : `${tr('runtimeLookupFailed')}: ${error}`
    sub = <div className="row-sub" title={error}>{msg}</div>
  } else if (!remote) {
    sub = <div className="row-sub">…</div>
  } else if (!latest) {
    sub = <div className="row-sub">{tr('runtimeNoneOnChannel')}</div>
  } else {
    sub = (
      <div className="row-sub">
        {active ? tr('runtimeNewer', { v: latest.commit }) : tr('runtimeLatest', { v: latest.commit })}
        {' · '}{tr(`runtimeChannel_${latest.channel}` as I18nKey)}
        {latest.archive_size > 0 ? ` · ${gb(latest.archive_size)}` : ''}
      </div>
    )
  }

  return (
    <>
      <div className="row runtime-heading">
        <span className="runtime-arch-icon" aria-hidden="true"><Cpu size={19} /></span>
        <div className="row-main">
          <div className="row-title">
            <h3>{tr('x86RuntimeLabel')}</h3>
            {active
              ? <span className="mono runtime-version" title={tr('runtimeCurrent')}>{active.bundled_with || active.commit}</span>
              : <span className="badge rg-p-badge">{tr('runtimeOnline')}</span>}
            {!running && switchRecommended && (
              <span className="badge rg-p-badge badge-warn">{tr('runtimeNotLatest')}</span>
            )}
            {!running && active && activeIsLatest && (
              <span className="badge rg-p-badge badge-ok">{tr('runtimeUpToDate')}</span>
            )}
          </div>
          {sub}
        </div>
        <div className="row-right">
          {running && task?.cancelable ? (
            <IconButton label={tr('pauseDownload')} icon={<Pause size={16} />} onClick={() => onCancel(task.id)} />
          ) : !running && error ? (
            <Button icon={<RefreshCw size={14} />} onClick={() => setReload((n) => n + 1)}>
              {tr('runtimeRetry')}
            </Button>
          ) : !running && updatable ? (
            <Button variant="primary" icon={<Download size={14} />} onClick={() => onInstall(latest!.commit)}>
              {tr(active ? 'runtimeUpdate' : 'runtimeInstall')}
            </Button>
          ) : null}
        </div>
      </div>
      {activePackage?.legacy && (
        <div className="row runtime-mode-row">
          <div className="row-main">
            <div className="row-title">{tr('runtimeGraphicsMode')}</div>
            <div className="row-sub">{tr('runtimeGraphicsModeHint')}</div>
          </div>
          <div className="row-right">
            <RuntimeGraphicsModes locale={locale} provider={activePackage.runtime} legacy={activePackage.legacy} onActivate={onActivate} />
          </div>
        </div>
      )}
      <div className="row">
        <div className="row-main">
          <div className="row-title">{tr('runtimeAlpha')}</div>
          <div className="row-sub">{tr('runtimeAlphaHint')}</div>
        </div>
        <div className="row-right">
          <Switch label={tr('runtimeAlpha')} checked={channel === 'alpha'} onChange={onChannel} />
        </div>
      </div>
    </>
  )
}
