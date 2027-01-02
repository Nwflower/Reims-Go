import React, { Suspense, lazy, useRef, useState } from 'react'
import { CreatingVMView } from './CreatingVMView'
import {
  ABOUT_ID,
  HOST_ID,
  INSTALLERS_ID,
  OVERVIEW_ID,
  PLUGINS_ID,
  SETTINGS_ID,
  TROUBLESHOOT_ID,
} from './Sidebar'
import { VMOverviewPage } from './VMOverviewPage'
import { VMPage } from './VMPage'
import { I18nKey, locText, t } from '../i18n'
import { useAppContext } from '../lib/appContext'
import { pluginViewKey } from '../lib/pluginViewRouter'
import type { PluginViewMeta } from '../lib/usePluginViews'
import { Button } from '../ui/controls'
import { hostCapabilities } from '../lib/hostCapabilities'
import { isFyRunMacOSActive } from '../lib/runtimeStatus'
import type { VMIconChoice, VMIconsMap } from '../lib/vmIconPrefs'
import { vmRefKey } from '../lib/vmRef'
import type { Task, VMInfo, VMListItem } from '../types'
import { api } from '../wails'

const HostView = lazy(() => import('./HostView').then((m) => ({ default: m.HostView })))
const TroubleshootPage = lazy(() => import('./TroubleshootPage').then((m) => ({ default: m.TroubleshootPage })))
const ImagesPage = lazy(() => import('./ImagesPage').then((m) => ({ default: m.ImagesPage })))
const PluginsPage = lazy(() => import('./PluginsPage').then((m) => ({ default: m.PluginsPage })))
const AppSettingsPage = lazy(() => import('./AppSettingsPage').then((m) => ({ default: m.AppSettingsPage })))
const AboutPage = lazy(() => import('./AboutPage').then((m) => ({ default: m.AboutPage })))

interface AppMainViewProps {
  loadError: string
  selectedCreating: { name: string; task?: Task } | undefined
  detailStale: boolean
  vmInfo: VMInfo | null
  pending: { field: string; from: string; to: string }[]
  hostReady: boolean
  canSuspendVM: (vm: VMListItem | undefined) => boolean
  macosMajors: Record<string, number | null>
  vmIcons: VMIconsMap
  fullscreenHotkey?: string
  dropping: boolean
  overviewHeroArt: React.ReactNode
  renderVMIcon: (vm: VMListItem, size: number) => React.ReactNode
  renderVMScreenArt: (vm: VMListItem) => React.ReactNode
  renderNativeInstallerSource: (nativeId: string, opts: { refreshSignal: number; onBusyChange: (busy: boolean) => void }) => React.ReactNode
  onDisplayNameSaved: (refKey: string, name: string) => void
  onVMIconChange: (refKey: string, choice: VMIconChoice | undefined) => void
  onOpenSettings?: () => void
  onRetryDetail?: () => void
  onChannel: (alpha: boolean) => void
  onInstallRuntime: (commit: string) => void
  onImportRuntime: () => Promise<void>
}

export const AppMainView: React.FC<AppMainViewProps> = (props) => {
  const {
    loadError, selectedCreating, detailStale, vmInfo, pending, hostReady, canSuspendVM,
    macosMajors, vmIcons, fullscreenHotkey, dropping, overviewHeroArt, renderVMIcon,
    renderVMScreenArt, renderNativeInstallerSource, onDisplayNameSaved, onVMIconChange,
    onOpenSettings, onRetryDetail, onChannel, onInstallRuntime, onImportRuntime,
  } = props
  const {
    state, locale, selected, selectedVM, selectedIsMacOS, effectiveState, detail,
    fixedModeSupported, busyActions, displayNames, tasks, actions, wizard, streams,
    plugins, renderPluginView, update, channel, setSelected, navigateHost, refresh,
    setLang, cancelTask, copy, typeText, pushToast, fail,
    appearance: { theme, themeMode, canLight, canDark, setThemeMode },
  } = useAppContext()
  const { pluginUI, activePluginRoute, activePluginView, pluginViewMeta, vmTabViews } = plugins
  const onRefresh = async (reload?: boolean) => { await refresh(reload) }

  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  const sleepBusyRef = useRef<Set<string>>(new Set())
  const [sleepBusyByVM, setSleepBusyByVM] = useState<Record<string, boolean>>({})

  const renderVMTabs = () => {
    if (!selectedVM || vmTabViews.length === 0) return null
    return (
      <div className="tabs rg-p-tabs" role="tablist" aria-label={tr('overview')}>
        <button type="button" role="tab" className="tab rg-p-tab" aria-selected={!activePluginRoute || activePluginRoute.location !== 'vm.tab'} onClick={plugins.closeView}>
          {tr('overview')}
        </button>
        {vmTabViews.map((view) => {
          const key = pluginViewKey({ pluginId: view.pluginId ?? '', viewId: view.id })
          const selectedTab = activePluginRoute?.location === 'vm.tab' && pluginViewKey(activePluginRoute) === key
          const metadata: PluginViewMeta | undefined = pluginViewMeta[key]
          return (
            <button key={key} type="button" role="tab" className="tab rg-p-tab" aria-selected={selectedTab} onClick={() => plugins.openViewFromClick(view, vmRefKey(selectedVM))}>
              {locText(view.title, locale, view.id)}{metadata?.badge ? ` · ${metadata.badge.text}` : ''}
            </button>
          )
        })}
      </div>
    )
  }

  return (
    <main className="main rg-p-main">
      <div className="scroll">
        {state?.vm_list_error && <div className="notice notice-error" role="alert">{state.vm_list_error}</div>}
        <Suspense fallback={null}>
          {!state ? (
            <div className="page">
              {loadError ? <div className="notice notice-error">{loadError}</div> : <span className="muted">…</span>}
            </div>
          ) : activePluginRoute && activePluginView ? (
            <>
              {activePluginRoute.location === 'vm.tab' && renderVMTabs()}
              {renderPluginView(activePluginRoute, activePluginView)}
            </>
          ) : selected === INSTALLERS_ID ? (
            <ImagesPage
              locale={locale}
              appearance={theme}
              pluginUI={pluginUI}
              onOpenPlugins={() => setSelected(PLUGINS_ID)}
              renderNativeSource={renderNativeInstallerSource}
            />
          ) : selected === PLUGINS_ID ? (
            <PluginsPage
              locale={locale}
              appearance={theme}
              safeMode={state.safe_mode}
              runtimeCommit={state.active_runtime?.commit}
              onRefresh={onRefresh}
              onError={fail}
              onThemeChanged={plugins.bumpThemeRevision}
              onLocaleSwitch={(l) => void setLang(l)}
              onOpenView={plugins.openView}
              onNavigate={navigateHost}
            />
          ) : selectedCreating ? (
            <CreatingVMView
              locale={locale}
              name={selectedCreating.name}
              task={selectedCreating.task}
              onCancel={cancelTask}
              onContinueBackground={() => setSelected(OVERVIEW_ID)}
              onViewLogs={() => streams.openLogs('app')}
            />
          ) : selected === OVERVIEW_ID && state.vms_loading ? (
            <div className="page" aria-busy="true"><span className="muted">…</span></div>
          ) : selected === OVERVIEW_ID ? (
            <VMOverviewPage
              host={state.host} locale={locale}
              vms={state.vms ?? []}
              transitions={state.transitions ?? {}}
              busyActions={busyActions}
              displayNames={displayNames}
              canSuspendVM={canSuspendVM}
              heroArt={overviewHeroArt}
              renderVMIcon={renderVMIcon}
              renderVMScreenArt={renderVMScreenArt}
              onSelectVM={setSelected}
              onPrimaryVM={actions.primaryAction}
              onVMAction={actions.onSidebarContextAction}
              onNewVM={wizard.openWizard}
              onOpenImages={() => setSelected(INSTALLERS_ID)}
            />
          ) : selected === TROUBLESHOOT_ID ? (
            <TroubleshootPage
              state={state}
              locale={locale}
              exportingDiagnostics={actions.diagExporting}
              onExportDiagnostics={() => void actions.handleExportDiagnostics()}
              onOpenLogs={() => streams.openLogs('app')}
              onRefresh={onRefresh}
              onError={fail}
            />
          ) : selectedVM?.state === 'driver_unavailable' ? (
            <div className="page">
              <h1>{displayNames[vmRefKey(selectedVM)] || selectedVM.name}</h1>
              <div className="notice notice-warn" role="status">
                <span>{tr('missingDriverHint', { id: selectedVM.driver_id ?? '—' })}</span>
                <Button onClick={() => setSelected(PLUGINS_ID)}>{tr('sidebarPlugins')}</Button>
                <Button onClick={() => void onRefresh(true)}>{tr('refresh')}</Button>
              </div>
            </div>
          ) : selectedVM ? (
            <>
              {renderVMTabs()}
              <VMPage
                locale={locale}
                name={selectedVM.name}
                driverID={selectedVM.driver_id ?? ''}
                displayName={displayNames[vmRefKey(selectedVM)] ?? ''}
                onDisplayNameSaved={(n) => onDisplayNameSaved(vmRefKey(selectedVM), n)}
                macosMajor={macosMajors[vmRefKey(selectedVM)] ?? null}
                vmIconChoice={vmIcons[vmRefKey(selectedVM)]}
                onVMIconChange={(choice) => onVMIconChange(vmRefKey(selectedVM), choice)}
                state={effectiveState}
                canSuspend={canSuspendVM(selectedVM)}
                currentAgentVersion={state.current_agent_version}
                guideActive={selectedIsMacOS && (state.active_guides?.includes(selectedVM.name) ?? false)}
                installGuideEnabled={!!state.install_guide_enabled}
                detail={detail}
                detailStale={detailStale}
                vmInfo={vmInfo}
                host={state.host}
                pending={pending}
                fixedModeSupported={fixedModeSupported}
                logLines={streams.logLines}
                busyAction={busyActions[vmRefKey(selectedVM)]}
                preventSleepBusy={!!sleepBusyByVM[vmRefKey(selectedVM)]}
                exportingDiagnostics={actions.diagExporting}
                onAction={actions.onVMAction}
                onPluginCommand={(pluginID, command, title) => {
                  void actions.runVMAction(vmRefKey(selectedVM), 'pluginCommand', async () => {
                    await api.InvokePluginCommand(pluginID, command, { vm: selectedVM.name })
                  }, title)
                }}
                onOpenHost={() => setSelected(HOST_ID)}
                onSettings={onOpenSettings}
                onRetryDetail={onRetryDetail}
                onOpenAffinity={() => actions.setAffinityTarget({ name: selectedVM.name, driverID: selectedVM.driver_id ?? '' })}
                onOpenFyRunMigrate={selectedIsMacOS && isFyRunMacOSActive(state.runtimes, state.active_runtime, state.fyrun)
                  ? () => actions.setFyrunMigrateTarget({ name: selectedVM.name, driverID: selectedVM.driver_id ?? '', autoStart: false })
                  : undefined}
                onDelete={() => actions.setDeleteTarget(vmRefKey(selectedVM))}
                onViewLogs={() => streams.openLogs('serial')}
                onCopy={copy}
                onTypeText={(text) => typeText(vmRefKey(selectedVM), selectedVM.driver_id ?? '', selectedVM.name, text)}
                onTogglePreventSleep={(enabled) => {
                  const targetKey = vmRefKey(selectedVM)
                  const targetName = selectedVM.name
                  if (sleepBusyRef.current.has(targetKey)) return
                  sleepBusyRef.current.add(targetKey)
                  setSleepBusyByVM((prev) => ({ ...prev, [targetKey]: true }))
                  return api.SetGuestPreventSleep(targetName, enabled)
                    .then(() => {
                      pushToast({ kind: 'ok', title: tr(enabled ? 'toastPreventSleepOn' : 'toastPreventSleepOff') })
                      return onRefresh(true)
                    })
                    .catch((e) => fail(tr('failGuestTools'), e))
                    .finally(() => {
                      sleepBusyRef.current.delete(targetKey)
                      setSleepBusyByVM((prev) => {
                        if (!prev[targetKey]) return prev
                        const next = { ...prev }
                        delete next[targetKey]
                        return next
                      })
                    })
                }}
                onDeliverFile={() => {
                  api.DeliverFileToGuest(selectedVM.name)
                    .then((fileName) => {
                      if (fileName) pushToast({ kind: 'ok', title: tr('toastFileDelivered', { name: fileName }) })
                    })
                    .catch((e) => fail(tr('failGuestTools'), e))
                }}
                onSavedConfig={() => {
                  pushToast({ kind: 'ok', title: tr(effectiveState === 'running' ? 'toastSavedNextStart' : 'toastSaved') })
                  void onRefresh(true)
                }}
                onToast={(title) => pushToast({ kind: 'ok', title })}
                onToastObj={pushToast}
                onError={fail}
                fullscreenHotkey={fullscreenHotkey}
                dropping={dropping}
                pluginUI={pluginUI}
                agentSession={(state.agent_sessions ?? []).find((s) => s.vm_key === vmRefKey(selectedVM) || (!s.driver_id && s.vm_name === selectedVM.name)) ?? null}
                provisionReady={selectedIsMacOS && (state.provision_ready_vms?.includes(vmRefKey(selectedVM)) ?? false)}
                autoInstallers={plugins.autoInstallers}
                onStopAgentSession={() => {
                  api.StopAgentSession(selectedVM.driver_id ?? '', selectedVM.name)
                    .then(() => onRefresh())
                    .catch((e) => fail(tr('remoteControlStop'), e))
                }}
                onPauseAgentSession={() => {
                  api.PauseAgentSession(selectedVM.driver_id ?? '', selectedVM.name)
                    .then(() => onRefresh())
                    .catch((e) => fail(tr('remoteControlPause'), e))
                }}
                onResumeAgentSession={() => {
                  api.ResumeAgentSession(selectedVM.driver_id ?? '', selectedVM.name)
                    .then(() => onRefresh())
                    .catch((e) => fail(tr('remoteControlResume'), e))
                }}
              />
            </>
          ) : selected === SETTINGS_ID || selected === ABOUT_ID ? (
            <AppSettingsPage
              state={state}
              locale={locale}
              locales={pluginUI?.locales}
              tasks={tasks}
              themeMode={themeMode}
              canLight={canLight}
              canDark={canDark}
              pluginViews={plugins.settingsPluginViews}
              initialTab={selected === ABOUT_ID ? 'about' : 'general'}
              updateDot={!!update.info?.has_update}
              aboutContent={(
                <Suspense fallback={null}>
                  <AboutPage
                    embedded
                    locale={locale}
                    appVersion={state.app_version}
                    appUpdateChannel={channel.appUpdateChannel}
                    onAppUpdateChannel={channel.setAppUpdateChannel}
                    appUpdate={update.info}
                    onCheckUpdate={update.check}
                    updateMode={hostCapabilities(state.host).update}
                    updatePhase={update.phase}
                    updateTask={update.task}
                    installing={update.installing}
                    onDownloadUpdate={update.download}
                    onCancelUpdate={() => { if (update.task) cancelTask(update.task.id) }}
                    onInstallUpdate={update.install}
                    onCopy={copy}
                    onError={fail}
                  />
                </Suspense>
              )}
              onThemeMode={setThemeMode}
              onSetLocale={setLang}
              onRefresh={onRefresh}
              onOpenPlugins={() => setSelected(PLUGINS_ID)}
              onOpenTroubleshoot={() => setSelected(TROUBLESHOOT_ID)}
              onOpenHost={() => setSelected(HOST_ID)}
              onToast={(title) => pushToast({ kind: 'ok', title })}
              onError={fail}
            />
          ) : (
            <HostView
              state={state}
              locale={locale}
              onRefresh={onRefresh}
              onOpenTroubleshoot={() => setSelected(TROUBLESHOOT_ID)}
              hostReady={hostReady}
              onError={fail}
              onToast={(title) => pushToast({ kind: 'ok', title })}
              runtimeTask={streams.runtimeTask}
              onChannel={onChannel}
              onInstallRuntime={onInstallRuntime}
              onImportRuntime={onImportRuntime}
              onCancelTask={cancelTask}
            />
          )}
        </Suspense>
      </div>
    </main>
  )
}
