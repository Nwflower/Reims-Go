import { AlertTriangle, Check, ChevronDown, Clock, Download, ExternalLink, Info, LoaderCircle, Pause, Plus, Trash, X } from 'lucide-react'
import React, { useEffect, useRef, useState } from 'react'
import '../i18n/domains/settings.gen'
import '../i18n/domains/wizard.gen'
import { WordmarkLoader } from '../components/WordmarkLoader'
import { I18nKey, parseAppError, t } from '../i18n'
import { macOSMajor } from './macosRelease'
import { isAppleSilicon } from '../lib/guestDrivers'
import { matchesRestoreImage, restoreImagePathMissing } from '../lib/restoreImages'
import {
  ActiveInstallerMatch,
  findActiveCachedTask,
  findActiveInstallerTask,
  groupUnmatchedInstallerTasks,
  isActiveInstallerTask,
  isInstallerTask,
  taskDetail,
  taskInstallerKey,
  taskInstallerKind,
  taskInstallerPhase,
  taskInstallerVersion,
  taskStopAction,
} from '../lib/tasks'
import { CachedInstaller, HostReport, Locale, Release, Task } from '../types'
import { Button, IconButton } from '../ui/controls'
import { api } from '../wails'
import { VersionArt } from './VersionArt'

const APPLE_SLA_URL = 'https://www.apple.com/legal/sla'

interface Props {
  locale: Locale
  host: HostReport
  tasks: Task[]
  refreshSignal?: number
  onBusyChange?: (busy: boolean) => void
  onCreateWithInstaller: (item: CachedInstaller) => void
  onError: (title: string, e: unknown) => void
  onToast: (title: string) => void
}

const gb = (b: number) => (b >= 1e9 ? `${(b / 1e9).toFixed(1)} GB` : `${Math.max(1, Math.ceil(b / 1e6))} MB`)

// reims-util preallocates the full image on start (~19.7 GB for an 18.4 GB
// release); reserve 10% headroom over the catalog size.
const needBytes = (r: Release) => r.size * 1.1

type ReleaseGroup = { key: string; title: string; major: number | null; releases: Release[] }

type DownloadedRow = {
  key: string
  title: string
  version: string
  kind: CachedInstaller['kind']
  cached?: CachedInstaller
  active: ActiveInstallerMatch | null
}

/** Newest point release first, one card per macOS major version. */
function groupReleases(releases: Release[]): ReleaseGroup[] {
  const groups = new Map<string, ReleaseGroup>()
  for (const release of releases) {
    const major = macOSMajor(release.version, release.title)
    const key = major === null ? release.title : String(major)
    const group = groups.get(key) ?? { key, title: release.title, major, releases: [] }
    group.releases.push(release)
    groups.set(key, group)
  }
  return [...groups.values()]
    .map((group) => ({ ...group, releases: group.releases.sort((a, b) => b.version.localeCompare(a.version, undefined, { numeric: true })) }))
    .sort((a, b) => (b.major ?? -1) - (a.major ?? -1) || a.title.localeCompare(b.title))
}

function formatOnlineTitle(version: string): string {
  const v = version.trim()
  if (!v || v.toLowerCase() === 'latest') return 'macOS'
  const words = v.split(/[-_\s]+/).filter(Boolean).map((w) => w[0].toUpperCase() + w.slice(1))
  return `macOS ${words.join(' ')}`
}

/** macOS image source view provided by the built-in `builtin.images.macos` plugin. */
export const InstallersPage: React.FC<Props> = ({
  locale, host, tasks, refreshSignal = 0, onBusyChange, onCreateWithInstaller, onError, onToast,
}) => {
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  const [cached, setCached] = useState<CachedInstaller[] | null>(null)
  const [cacheError, setCacheError] = useState(false)
  const [releases, setReleases] = useState<Release[] | null>(null)
  const [releasesErr, setReleasesErr] = useState('')
  const [confirmDelete, setConfirmDelete] = useState('')
  const lastRefreshRef = useRef(refreshSignal)
  const onBusyChangeRef = useRef(onBusyChange)
  onBusyChangeRef.current = onBusyChange

  const releaseKind = isAppleSilicon(host) ? 'ipsw' : 'offline'
  const installerTasks = tasks.filter((task) => isInstallerTask(task) && (releaseKind === 'ipsw') === (taskInstallerKind(task) === 'ipsw'))
  const activeInstallerTasks = installerTasks.filter(isActiveInstallerTask)
  const installerTasksSig = installerTasks
    .map((x) => `${x.id}:${x.status}:${x.installer_phase ?? ''}`)
    .sort()
    .join('|')

  const loadCached = () => api.ListInstallers()
    .then((l) => { setCached(l ?? []); setCacheError(false) })
    .catch((e) => { setCacheError(true); onError(tr('failGeneric'), e) })
  const loadReleases = () => {
    setReleases(null)
    setReleasesErr('')
    api.ListOfflineReleases()
      .then((l) => setReleases(l ?? []))
      .catch((e) => setReleasesErr(parseAppError(e).summary))
  }
  useEffect(() => { loadReleases() }, [])
  useEffect(() => {
    if (refreshSignal !== lastRefreshRef.current) {
      lastRefreshRef.current = refreshSignal
      loadCached()
      loadReleases()
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [refreshSignal])
  useEffect(() => {
    onBusyChangeRef.current?.(releases === null && !releasesErr)
  }, [releases, releasesErr])
  useEffect(() => () => { onBusyChangeRef.current?.(false) }, [])
  // Refresh the downloaded list whenever an installer download starts, shifts phase, or ends.
  useEffect(() => {
    setConfirmDelete('')
    loadCached()
  }, [installerTasksSig])

  const openSLA = () => {
    api.OpenURL(APPLE_SLA_URL).catch((e) => onError(tr('failGeneric'), e))
  }

  const matchesRelease = (item: CachedInstaller, r: Release) => releaseKind === 'ipsw'
    ? matchesRestoreImage(item, r.version, r.build)
    : item.kind === 'offline' && item.version === r.version
  const downloaded = (r: Release) => (cached ?? []).find((c) => matchesRelease(c, r) && !!c.path && !c.partial)
  const partial = (r: Release) => (cached ?? []).find((c) => matchesRelease(c, r) && c.partial)
  const missingRestorePath = (r: Release) => releaseKind === 'ipsw' && restoreImagePathMissing(cached ?? [], r.version, r.build)
  const activeForRelease = (version: string) => findActiveInstallerTask(activeInstallerTasks, releaseKind, version)

  const download = (version: string) => {
    api.DownloadInstaller(version).catch((e) => onError(tr('failDownload'), e))
  }

  const cancelTask = (task: Task) => {
    api.CancelTask(task.id).catch((e) => onError(tr('failGeneric'), e))
  }

  const remove = async (name: string) => {
    if (confirmDelete !== name) { setConfirmDelete(name); return }
    setConfirmDelete('')
    try {
      await api.DeleteInstaller(name)
      onToast(tr('toastDeleted', { name }))
      loadCached()
    } catch (e) {
      onError(tr('failDelete'), e)
    }
  }

  const progress = (task: Task) => {
    if (taskInstallerPhase(task) === 'queued') {
      return (
        <span className="task-inline row-sub">
          <Clock size={14} aria-hidden="true" />
          <span>{tr('installersQueuedDesc')}</span>
        </span>
      )
    }
    return (
      <span className="task-inline row-sub">
        <LoaderCircle size={14} className="spin" aria-hidden="true" />
        {task.percent >= 0 && (
          <span className="progress rg-p-progress" aria-hidden="true">
            <span className="progress-fill" style={{ transform: `scaleX(${Math.max(0, Math.min(1, task.percent / 100))})` }} />
          </span>
        )}
        <span>{task.percent >= 0 ? `${Math.floor(task.percent)}%` : ''} {taskDetail(task)}</span>
      </span>
    )
  }

  const remainingGB = (r: Release) => releaseKind === 'ipsw'
    ? Math.max(0, r.size - (partial(r)?.bytes ?? 0)) / (2 ** 30)
    : needBytes(r) / 1e9
  const spaceShort = (r: Release) => !downloaded(r) && !missingRestorePath(r) && !activeForRelease(r.version) && host.free_disk_gb > 0 && host.free_disk_gb < remainingGB(r)

  const releaseAction = (r: Release) => {
    const active = activeForRelease(r.version)
    if (active) {
      const task = active.primary
      const queued = taskInstallerPhase(task) === 'queued'
      if (queued) {
        return <span className="badge rg-p-badge" role="status">{tr('installersQueued')}</span>
      }
      return (
        <span className="badge rg-p-badge badge-accent installer-active-status" role="status">
          <LoaderCircle size={12} className="spin" aria-hidden="true" />
          <span>
            {task.percent >= 0
              ? tr('installersDownloadingPct', { p: Math.floor(task.percent) })
              : tr('installersDownloading')}
          </span>
        </span>
      )
    }
    const item = downloaded(r)
    if (item) {
      return (
        <Button variant="primary" icon={<Plus size={14} />} onClick={() => onCreateWithInstaller(item)}>
          {tr('installersCreateVM')}
        </Button>
      )
    }
    if (missingRestorePath(r)) return <span className="warn-text" role="status">{tr('installersCacheUnavailable')}</span>
    if (releaseKind === 'ipsw' && cacheError) return <Button onClick={loadCached}>{tr('installersRetry')}</Button>
    return (
      <Button icon={<Download size={14} />} disabled={spaceShort(r) || (releaseKind === 'ipsw' && cached === null)} onClick={() => download(r.version)}>
        {partial(r) ? tr('installersResume') : tr('installersDownload')}
      </Button>
    )
  }

  const releaseMeta = (r: Release) => {
    const details = [r.posted, r.size > 0 ? gb(r.size) : ''].filter(Boolean).join(' · ')
    if (!details) return null
    return <div className="row-sub">
      {details}
      {spaceShort(r) && <span className="warn-text"> · {tr('installersNoSpace', { need: Math.ceil(remainingGB(r)), free: host.free_disk_gb.toFixed(0) })}</span>}
    </div>
  }

  const matchedTaskIDs = new Set<string>()
  const cachedRows: DownloadedRow[] = (cached ?? []).filter((item) => releaseKind !== 'ipsw' || item.kind === 'ipsw').map((c) => {
    const active = findActiveCachedTask(activeInstallerTasks, c)
    if (active) {
      for (const id of active.matchedIDs) matchedTaskIDs.add(id)
    }
    return {
      key: c.name,
      title: c.title ?? c.name,
      version: c.version ?? '',
      kind: c.kind,
      cached: c,
      active,
    }
  })

  const virtualRows: DownloadedRow[] = groupUnmatchedInstallerTasks(activeInstallerTasks, matchedTaskIDs).map((active) => {
    const task = active.primary
    const kind = taskInstallerKind(task) || 'offline'
    const version = taskInstallerVersion(task)
    if (kind === 'offline' || kind === 'ipsw') {
      const rel = (releases ?? []).find((r) => r.version.toLowerCase() === version.toLowerCase())
      return {
        key: `active-${taskInstallerKey(task) || task.id}`,
        title: rel?.title ?? 'macOS',
        version: rel?.version ?? version,
        kind,
        active,
      }
    }
    if (kind === 'arm-ipsw') {
      return { key: `active-${task.id}`, title: task.subject, version, kind: 'ipsw', active }
    }
    return {
      key: `active-${taskInstallerKey(task) || task.id}`,
      title: formatOnlineTitle(version),
      version: '',
      kind: 'online',
      active,
    }
  })

  const rowPriority = (row: DownloadedRow) => {
    if (!row.active) return 2
    return taskInstallerPhase(row.active.primary) === 'queued' ? 1 : 0
  }
  const downloadedRows = [...virtualRows, ...cachedRows].sort((a, b) => rowPriority(a) - rowPriority(b))

  const groups = groupReleases(releases ?? [])
  const showDownloaded = downloadedRows.length > 0

  return (
    <div className="macos-images-view">
      <div className="notice notice-info macos-sla-notice" role="note">
        <span className="notice-main">
          <Info size={15} className="notice-icon" aria-hidden="true" />
          <span>{tr('macosSlaNotice')}</span>
        </span>
        <Button icon={<ExternalLink size={13} aria-hidden="true" />} onClick={openSLA}>
          {tr('macosSlaButton')}
        </Button>
      </div>

      {showDownloaded && (
        <section className="section">
          <div className="section-title">
            <span>{tr('installersDownloaded')}</span>
            <span className="section-count">{downloadedRows.length}</span>
          </div>
          <div className="list installer-list">
              {downloadedRows.map((row) => {
                const c = row.cached
                const active = row.active
                const task = active?.primary
                const queued = !!task && taskInstallerPhase(task) === 'queued'
                const vmName = task
                  ? (task.vm || (task.kind === 'vm-create' || task.kind === 'recovery-download' ? task.subject : ''))
                  : ''
                const waitingVMs = active?.waitingVMs ?? []
                const stop = task ? taskStopAction(locale, task) : null
                return (
                  <div className="row installer-row" key={row.key} title={c?.name ?? row.title}>
                    <span className="installer-art">
                      <VersionArt shape="tile" major={macOSMajor(row.version, row.title)} name={row.title} />
                    </span>
                    <div className="row-main">
                      <div className="row-title">
                        <span>{row.title}{row.version ? ` ${row.version}` : ''}</span>
                        {!task && c?.kind === 'offline' && !c.partial && <span className="badge rg-p-badge badge-ok">{tr('installersKindOffline')}</span>}
                        {!task && c?.kind === 'ipsw' && !c.partial && <span className="badge rg-p-badge badge-ok">IPSW</span>}
                        {(!task && c?.kind === 'online' && !c.partial) || (task && row.kind === 'online')
                          ? <span className="badge rg-p-badge">{tr('installersKindOnline')}</span>
                          : null}
                        {c?.partial && !task && <span className="badge rg-p-badge badge-warn">{tr('installersPartial')}</span>}
                        {task && vmName && (
                          <span className={`badge rg-p-badge ${queued ? '' : 'badge-accent'}`}>
                            {tr(queued ? 'installersQueuedForVM' : 'installersDownloadingForVM', { vm: vmName })}
                          </span>
                        )}
                        {task && !vmName && waitingVMs.length > 0 && (
                          <span className="badge rg-p-badge badge-accent">
                            {tr('installersWaitingVM', { vm: waitingVMs.join(', ') })}
                          </span>
                        )}
                        {task && !vmName && queued && (
                          <span className="badge rg-p-badge">{tr('installersQueued')}</span>
                        )}
                      </div>
                      {task ? progress(task) : c ? (
                        <div className="row-sub">{gb(c.bytes)}{c.build ? ` · ${c.build}` : ''}</div>
                      ) : null}
                    </div>
                    <div className="row-right">
                      {task && stop ? (
                        <IconButton
                          label={stop.label}
                          icon={stop.kind === 'cancel' ? <X size={16} /> : <Pause size={16} />}
                          onClick={() => cancelTask(task)}
                        />
                      ) : c ? (
                        <>
                          {!c.partial && !!c.path && c.kind !== 'other' && (c.kind !== 'ipsw' || releaseKind === 'ipsw') && (
                            <Button variant={c.kind === 'online' ? 'secondary' : 'primary'} icon={<Plus size={14} />} onClick={() => onCreateWithInstaller(c)}>
                              {tr('installersCreateVM')}
                            </Button>
                          )}
                          {c.partial && c.version && (c.kind === 'offline' || (c.kind === 'ipsw' && (releases ?? []).some((r) => matchesRelease(c, r)))) && (
                            <Button icon={<Download size={14} />} onClick={() => download(c.version!)}>{tr('installersResume')}</Button>
                          )}
                          {confirmDelete === c.name ? (
                            <Button variant="danger" onClick={() => remove(c.name)}>{tr('installersDeleteConfirm')}</Button>
                          ) : (
                            <IconButton label={tr('installersDelete')} icon={<Trash size={15} />} onClick={() => remove(c.name)} />
                          )}
                        </>
                      ) : null}
                    </div>
                  </div>
                )
              })}
            </div>
        </section>
      )}

      <section className="section">
        <div className="section-title">{tr('installersAvailable')}</div>
        {releasesErr ? (
          <div className="notice notice-error" role="alert">
            <span className="notice-main">
              <AlertTriangle size={15} className="notice-icon" aria-hidden="true" />
              <span>{releaseKind === 'ipsw' ? releasesErr : tr('offlineListFailedDetail', { err: releasesErr })}</span>
            </span>
            <Button onClick={loadReleases}>{tr('installersRetry')}</Button>
          </div>
        ) : releases === null ? (
          <WordmarkLoader className="installers-loader" label={tr('offlineLoading')} />
        ) : (
          <div className="release-list">
            {groups.map((group, groupIndex) => {
              const [latest, ...older] = group.releases
              return (
                <article className="release-card" key={group.key}>
                  <div className="release-latest">
                    <span className="release-art">
                      <VersionArt shape="tile" major={group.major} name={group.title} />
                    </span>
                    <div className="release-copy">
                      <div className="row-title release-title">
                        <span>{latest.title}</span>
                        <strong>{latest.version}</strong>
                        {groupIndex === 0 && <span className="badge rg-p-badge badge-accent">{tr('installersLatest')}</span>}
                        {downloaded(latest) && <Check size={15} className="ok-text" aria-label={tr('offlineCached')} />}
                      </div>
                      {releaseMeta(latest)}
                    </div>
                    <div className="row-right">{releaseAction(latest)}</div>
                  </div>
                  {older.length > 0 && (
                    <details className="release-history">
                      <summary>
                        <span>{tr('installersOlder', { count: older.length })}</span>
                        <ChevronDown size={14} aria-hidden="true" />
                      </summary>
                      <div className="release-history-list">
                        {older.map((r) => (
                          <div className="release-history-row" key={r.product}>
                            <div className="row-main">
                              <div className="row-title">
                                <span>{r.version}</span>
                                <span className="muted">{r.build}</span>
                                {downloaded(r) && <span className="badge rg-p-badge badge-ok">{tr('offlineCached')}</span>}
                              </div>
                              {releaseMeta(r)}
                            </div>
                            <div className="row-right">{releaseAction(r)}</div>
                          </div>
                        ))}
                      </div>
                    </details>
                  )}
                </article>
              )
            })}
          </div>
        )}
      </section>
    </div>
  )
}
