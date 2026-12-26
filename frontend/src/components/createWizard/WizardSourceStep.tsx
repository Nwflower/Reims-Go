import React, { Suspense, lazy, useEffect, useState } from 'react'
import { I18nKey, locText, parseAppError, t } from '../../i18n'
import { STAMBHA_DRIVER_ID } from '../../lib/endpoints'
import { filePickerPattern, hasGuestImagePicker } from '../../lib/guestDrivers'
import { cachedARMImage } from '../../lib/restoreImages'
import { ActiveInstallerMatch, taskInstallerPhase } from '../../lib/tasks'
import type { CachedInstaller, CreateOpts, Distribution, DriverSummary, HostReport, Locale, Release, Task } from '../../types'
import { Button } from '../../ui/controls'
import { PopupSelect, Segmented, SetGroup, SetRow } from '../../ui/settings'
import { api } from '../../wails'
import { RestoreImageSource } from '../RestoreImageSource'
import { SOURCES, type WizardDraft, WizardSourceMode } from './wizardDefaults'

const SchemaForm = lazy(() => import('../SchemaForm').then((m) => ({ default: m.SchemaForm })))

interface Props {
  locale: Locale
  host: HostReport
  drivers: DriverSummary[]
  driverID: string
  activeDriver: DriverSummary | undefined
  legacyDriver: boolean
  restoreField: string | undefined
  restorePath: string
  driverOpts: Record<string, unknown>
  driverCreating: boolean
  tasks: Task[]
  draft?: WizardDraft | null
  opts: CreateOpts
  releases: Release[] | null
  releasesErr: string
  needGB: number
  armImageTask?: Task
  armMode?: 'ipsw' | 'manual'
  hiddenFields: string[]
  distributions?: Distribution[]
  distroBootModes?: string[]
  distroTask?: Task
  driverReadinessWarn?: string
  onArmMode: (mode: 'ipsw' | 'manual') => void
  isCached: (v: string) => boolean
  activeRelease: (v: string) => ActiveInstallerMatch | null
  onSelectDriver: (id: string) => void
  onDriverOpts: (next: Record<string, unknown>) => void
  onRestorePath: (path: string) => void
  onCancelTask: (id: string) => Promise<void>
  onErr: (msg: string) => void
  onSelectSource: (mode: WizardSourceMode) => void
  onPatchOpts: (patch: Partial<CreateOpts>) => void
  onPickFile: (field: 'installer' | 'disk', pattern: string) => Promise<void>
}

export const WizardSourceStep: React.FC<Props> = ({
  locale,
  host,
  drivers,
  driverID,
  activeDriver,
  legacyDriver,
  restoreField,
  restorePath,
  driverOpts,
  driverCreating,
  tasks,
  draft,
  opts,
  releases,
  releasesErr,
  needGB,
  armImageTask,
  armMode,
  hiddenFields,
  distributions = [],
  distroBootModes = [],
  distroTask,
  driverReadinessWarn = '',
  onArmMode,
  isCached,
  activeRelease,
  onSelectDriver,
  onDriverOpts,
  onRestorePath,
  onCancelTask,
  onErr,
  onSelectSource,
  onPatchOpts,
  onPickFile,
}) => {
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  // Opening the wizard from a cached IPSW (Images → Create VM) already fixes
  // restore_ipsw, so the restore image section would only repeat that choice.
  const armRestoreActive = driverID === STAMBHA_DRIVER_ID && armMode !== 'manual' && !draft?.restoreImage?.path
  const [armCached, setArmCached] = useState<CachedInstaller | null>()
  const armTaskPath = armImageTask?.status === 'done' && armImageTask.result ? armImageTask.result : ''
  const armTaskSig = `${armImageTask?.id ?? ''}:${armImageTask?.status ?? ''}`
  const armReady = armCached !== undefined || !!armTaskPath
  const armPath = armCached?.path || armTaskPath
  const armFileName = armPath.split(/[\\/]/).pop() || armPath

  // Keep detecting an already downloaded IPSW from the installer cache so the
  // wizard still offers it after reopening or once the finished task expires.
  useEffect(() => {
    if (!armRestoreActive) return
    let live = true
    api.ListInstallers()
      .then((items) => { if (live) setArmCached(cachedARMImage(items) ?? null) })
      .catch((e) => {
        console.warn('[wizard] ListInstallers failed:', e)
        if (live) setArmCached((prev) => prev === undefined ? null : prev)
      })
    return () => { live = false }
  }, [armRestoreActive, armTaskSig])

  return (
    <div className="v2-wiz-stack">
      {drivers.length > 1 && (
        <SetGroup title={tr('wizardDriverGroup')}>
          <SetRow
            title={tr('wizardDriverType')}
            disabled={driverCreating}
            control={
              <PopupSelect
                label={tr('wizardDriverType')}
                value={driverID}
                options={drivers.map((d) => ({
                  value: d.id,
                  label: locText(d.name, locale, d.id),
                }))}
                onChange={onSelectDriver}
              />
            }
          />
        </SetGroup>
      )}

      {!activeDriver ? (
        <div className="notice notice-error" role="alert">{tr('wizardNoDriver')}</div>
      ) : !legacyDriver ? (
        <div className="stack-3">
          {driverReadinessWarn && (
            <div className="notice notice-warn" role="status">{driverReadinessWarn}</div>
          )}
          {restoreField && (
            <RestoreImageSource
              key={activeDriver.id}
              locale={locale}
              host={host}
              tasks={tasks}
              initialImage={draft?.restoreImage}
              disabled={driverCreating}
              selectedPath={restorePath}
              onPathChange={onRestorePath}
              onCancelTask={onCancelTask}
            />
          )}
          <SetGroup title={tr('wizardBasics')}>
            <SetRow
              title={tr('vmName')}
              disabled={driverCreating}
              control={
                <input
                  aria-label={tr('vmName')}
                  className="input rg-p-input"
                  value={opts.name}
                  onChange={(e) => onPatchOpts({ name: e.target.value })}
                />
              }
            />
            {armMode && (
              <SetRow
                title={tr('armInstallMode')}
                desc={armMode === 'ipsw' ? tr('armInstallModeIPSWDesc') : tr('armInstallModeManualDesc')}
                block={<Segmented wide label={tr('armInstallMode')} value={armMode} onChange={onArmMode} options={[
                  { value: 'ipsw', label: tr('armInstallModeIPSW'), disabled: driverCreating },
                  { value: 'manual', label: tr('armInstallModeManual'), disabled: driverCreating },
                ]} />}
              />
            )}
            {distributions.length > 0 && activeDriver.create_schema?.properties?.distro && (
              <>
                <SetRow
                  title={locText(activeDriver.create_schema.properties.distro.title, locale, tr('wizardDistribution'))}
                  disabled={driverCreating}
                  control={
                    <PopupSelect
                      label={locText(activeDriver.create_schema.properties.distro.title, locale, tr('wizardDistribution'))}
                      value={String(driverOpts.distro ?? distributions[0].id)}
                      options={distributions.map((dist) => ({
                        value: dist.id,
                        label: dist.name,
                        detail: dist.supported_boot_modes.join(' · '),
                      }))}
                      onChange={(distro) => onDriverOpts({ ...driverOpts, distro })}
                    />
                  }
                />
                <SetRow
                  title={tr('wizardOfficialImage')}
                  desc={distroTask?.status === 'running'
                    ? (distroTask.step || tr('wizardOfficialImageDownloading'))
                    : distroTask?.status === 'done'
                      ? tr('wizardOfficialImageVerified')
                      : distroTask?.status === 'failed'
                        ? <span className="warn-text">{distroTask.error}</span>
                        : tr('wizardOfficialImageHint')}
                  control={distroTask?.status === 'running' ? (
                    <Button variant="ghost" onClick={() => void onCancelTask(distroTask.id)}>
                      {tr('cancel')}
                    </Button>
                  ) : (
                    <Button
                      disabled={driverCreating}
                      onClick={() => {
                        onErr('')
                        const distroID = String(driverOpts.distro ?? distributions[0]?.id ?? '').trim()
                        if (!distroID) return
                        void api.DownloadDistributionAssets({
                          distro_id: distroID,
                          boot_modes: distroBootModes,
                        }).catch((e) => onErr(parseAppError(e).summary))
                      }}
                    >
                      {tr('wizardOfficialImageDownload')}
                    </Button>
                  )}
                />
              </>
            )}
          </SetGroup>
          {armRestoreActive && armReady && (
            <SetGroup title={tr('armRestoreGroup')} note={
              ['hdd', 'usb', 'removable', 'network'].includes(host.data_root_drive_type ?? '')
                ? <span className="warn-text">{tr('armRestoreSlowDiskWarn')}</span> : undefined
            }>
              {armPath ? (
                <SetRow
                  title={tr('armRestoreDownloaded')}
                  desc={<span className="mono path-text">{armFileName}</span>}
                  control={armMode === 'ipsw' && (
                    <Button disabled={driverCreating || driverOpts.restore_ipsw === armPath}
                      onClick={() => onDriverOpts({ ...driverOpts, restore_ipsw: armPath })}>
                      {tr('activate')}
                    </Button>
                  )}
                />
              ) : (
                <SetRow
                  title={tr('armRestoreVersion')}
                  desc={tr('armRestoreMediaHint')}
                  control={
                    <Button
                      busy={armImageTask?.status === 'running'}
                      onClick={() => {
                        onErr('')
                        void api.DownloadARMImage().catch((e) => onErr(parseAppError(e).summary))
                      }}
                    >
                      {tr('armRestoreDownload')}
                    </Button>
                  }
                />
              )}
            </SetGroup>
          )}
          {activeDriver.create_schema && (
            <Suspense fallback={null}>
              <SchemaForm
                key={activeDriver.id}
                locale={locale}
                schema={activeDriver.create_schema}
                values={driverOpts}
                disabled={driverCreating}
                hideFields={[
                  ...(restoreField ? [restoreField] : hiddenFields),
                  ...(distributions.length > 0 && activeDriver.create_schema?.properties?.distro ? ['distro'] : []),
                ]}
                onChange={onDriverOpts}
                pathFields={driverID === STAMBHA_DRIVER_ID ? {
                  restore_ipsw: '*.ipsw',
                  boot_volume: true,
                  raw_disk: '*.qcow2;*.raw;*.img',
                  usb_image: '*.raw;*.img;*.bin',
                } : undefined}
                filePicker={(activeDriver.builtin || activeDriver.file_picker_allowed) ? {
                  supports: (prop) => hasGuestImagePicker(activeDriver, prop),
                  pick: (label, prop) => api.PickFile(label, filePickerPattern(activeDriver, prop) ?? '*.ipsw'),
                } : undefined}
              />
            </Suspense>
          )}
        </div>
      ) : (
        <>
          <div className="source-cards v2-wiz-source-grid" role="radiogroup" aria-label={tr('step1')}>
            {SOURCES.map((s) => {
              const Icon = s.icon
              const on = opts.source_mode === s.mode
              return (
                <label key={s.mode} className="source-card v2-wiz-source-card" data-selected={on || undefined}>
                  <input
                    type="radio"
                    name="source"
                    checked={on}
                    onChange={() => onSelectSource(s.mode)}
                  />
                  <span className={`source-icon source-icon-${s.mode} v2-wiz-source-icon`} aria-hidden="true">
                    <Icon size={20} />
                  </span>
                  <span className="source-title v2-wiz-source-title">
                    {tr(s.title)}
                    {s.mode === 'offline' && (
                      <span className="badge rg-p-badge badge-accent">{tr('recommendedBadge')}</span>
                    )}
                  </span>
                  <span className="source-sub v2-wiz-source-sub">{tr(s.sub)}</span>
                </label>
              )
            })}
          </div>
          <div className="rg-slot-anchor" data-rg-slot="create.source" />

          <div className="v2-wiz-source-detail">
            <SetGroup>
              {opts.source_mode === 'apple' && (
                <SetRow
                  title={tr('macosVersion')}
                  control={
                    <PopupSelect
                      id="vm-macos"
                      label={tr('macosVersion')}
                      value={opts.macos || 'tahoe'}
                      onChange={(macos) => onPatchOpts({ macos })}
                      options={[{ value: 'tahoe', label: 'macOS Tahoe' }]}
                    />
                  }
                />
              )}
              {opts.source_mode === 'offline' && (
                <SetRow
                  title={tr('macosVersion')}
                  desc={releasesErr
                    ? <span className="warn-text">{tr('offlineListFailedDetail', { err: releasesErr })}</span>
                    : needGB > 0 && host.free_disk_gb > 0 && host.free_disk_gb < needGB + 10
                      ? <span className="warn-text">{tr('offlineSpaceWarn', { free: host.free_disk_gb.toFixed(0), need: needGB })}</span>
                      : tr('offlineHint')}
                  control={!releases
                    ? <span className="muted">{releasesErr ? '—' : tr('offlineLoading')}</span>
                    : (
                      <PopupSelect
                        id="vm-release"
                        label={tr('macosVersion')}
                        value={opts.macos}
                        onChange={(macos) => onPatchOpts({ macos })}
                        options={releases.map((r) => {
                          const active = activeRelease(r.version)
                          const statusTag = isCached(r.version)
                            ? tr('offlineCached')
                            : active
                              ? tr(taskInstallerPhase(active.primary) === 'queued' ? 'offlineQueued' : 'offlineDownloading')
                              : ''
                          return {
                            value: r.version,
                            label: `macOS ${r.version}`,
                            detail: `${(r.size / 1e9).toFixed(1)} GB${statusTag ? ` · ${statusTag}` : ''}`,
                          }
                        })}
                      />
                    )}
                />
              )}
              {(opts.source_mode === 'installer' || opts.source_mode === 'disk') && (() => {
                const isInstaller = opts.source_mode === 'installer'
                const file = (isInstaller ? opts.installer : opts.disk) ?? ''
                return (
                  <SetRow
                    title={tr(isInstaller ? 'srcInstallerTitle' : 'srcDiskTitle')}
                    desc={file ? <span className="mono path-text" title={file}>{file}</span> : tr('wizNoFile')}
                    control={
                      <Button onClick={() => (isInstaller
                        ? void onPickFile('installer', '*.img;*.dmg')
                        : void onPickFile('disk', '*.qcow2;*.img;*.vmdk;*.raw'))}
                      >
                        {tr('wizChooseFile')}
                      </Button>
                    }
                  />
                )
              })()}
            </SetGroup>
          </div>
        </>
      )}
    </div>
  )
}
