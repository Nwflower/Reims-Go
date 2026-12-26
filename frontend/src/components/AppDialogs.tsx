import React, { Suspense, lazy } from 'react'
import type { WizardDraft } from './CreateWizard'
import { DeleteDialog } from './DeleteDialog'
import { ElevationDialog } from './ElevationDialog'
import { HostConfirmDialog } from './HostConfirmDialog'
import { CloneDialog } from './CloneDialog'
import { SendTextDialog } from './SendTextDialog'
import { I18nKey, t } from '../i18n'
import { hasStambhaRuntime, STAMBHA_DRIVER_ID } from '../lib/endpoints'
import type { DriverSettings } from '../lib/driverSettings'
import { latestVMStats } from '../lib/vmStats'
import { vmRefKey } from '../lib/vmRef'
import type { PluginViewRoute } from '../lib/pluginViewRouter'
import type { AppState, AutoInstallerProviderView, AutoInstallStartRequest, CreateOpts, DriverSummary, Locale, ProvisionRequest, Task, VMDetail, VMListItem, ViewContribution } from '../types'
import { Button } from '../ui/controls'
import { ConfirmDialog, Modal } from '../ui/dialog'
import type { ToastInput } from '../ui/toast'
import { api, type ConfirmPrompt, type ElevationPrompt } from '../wails'

const CreateWizard = lazy(() => import('./CreateWizard').then((m) => ({ default: m.CreateWizard })))
const DriverSettingsDialog = lazy(() => import('./DriverSettingsDialog').then((m) => ({ default: m.DriverSettingsDialog })))
const SettingsModal = lazy(() => import('./SettingsModal').then((m) => ({ default: m.SettingsModal })))
const AffinityDialog = lazy(() => import('./AffinityDialog').then((m) => ({ default: m.AffinityDialog })))

interface AppDialogsProps {
  locale: Locale
  state: AppState | null
  detail: VMDetail | null
  selectedVM: VMListItem | undefined
  selectedIsMacOS: boolean
  effectiveState: string
  fixedModeSupported: boolean
  diskCacheSupported: boolean
  aspectLockSupported: boolean
  runningVMCount: number
  tasks: Task[]
  displayNames: Record<string, string>

  showWizard: boolean
  wizardDraft: WizardDraft | null
  autoInstallers?: AutoInstallerProviderView[]
  wizardDrivers: DriverSummary[]
  onCloseWizard: () => void
  onDriverCreated: (driverID: string, name: string) => void
  onSubmitCreate: (payload: CreateOpts, draft: WizardDraft, autoInstall?: AutoInstallStartRequest, provision?: ProvisionRequest) => void

  runnerReady: boolean
  driverSettings?: DriverSettings
  showSettings: boolean
  onCloseSettings: () => void
  onSavedSettings: (immediate?: boolean) => void

  affinityTarget: { name: string; driverID: string } | null
  affinityVersion: number
  onOpenAffinity: (target: { name: string; driverID: string }) => void
  onCloseAffinity: () => void
  onAffinityApplied: (st: { running?: boolean; effective_cpus?: number[]; live_mask_hex?: string; effective_mask_hex?: string }) => void

  updateConfirming: boolean
  updateLatest: string
  onCancelInstallUpdate: () => void
  onConfirmInstallUpdate: () => void

  deleteTarget: string | null
  onCancelDelete: () => void
  onConfirmDelete: (keepFiles: boolean) => void

  closeDownloadsOpen: boolean
  onCancelCloseDownloads: () => void

  elevationQueue: ElevationPrompt[]
  onResolveElevation: (id: string, approved: boolean) => void

  confirmQueue: ConfirmPrompt[]
  onResolveConfirm: (id: string, approved: boolean, durationMinutes: number, untilPhaseExit: boolean) => void

  discardSuspendTarget: string | null
  onCancelDiscardSuspend: () => void
  onConfirmDiscardSuspend: () => void

  cloneSource: { name: string; driverID: string } | null
  onCancelClone: () => void
  onConfirmClone: (cloneName: string) => void

  sendTextTarget: string | null
  onCancelSendText: () => void
  onConfirmSendText: (vmKey: string, driverID: string, vmName: string, text: string) => void

  pluginDialogs: PluginViewRoute[]
  findRouteView: (route: PluginViewRoute) => ViewContribution | undefined
  renderPluginView: (route: PluginViewRoute, view: ViewContribution, asDialog: boolean) => React.ReactNode

  findVM: (keyOrName: string) => VMListItem | undefined
  onCopy: (text: string) => void
  onRefresh: (reloadDetail?: boolean) => void
  onToast: (toast: ToastInput) => void
}

export const AppDialogs: React.FC<AppDialogsProps> = (props) => {
  const {
    locale, state, detail, selectedVM, selectedIsMacOS, effectiveState,
    fixedModeSupported, diskCacheSupported, aspectLockSupported, runningVMCount, tasks, displayNames,
    showWizard, wizardDraft, autoInstallers, wizardDrivers, onCloseWizard, onDriverCreated, onSubmitCreate,
    driverSettings, showSettings, onCloseSettings, onSavedSettings,
    affinityTarget, affinityVersion, onOpenAffinity, onCloseAffinity, onAffinityApplied,
    updateConfirming, updateLatest, onCancelInstallUpdate, onConfirmInstallUpdate,
    deleteTarget, onCancelDelete, onConfirmDelete,
    closeDownloadsOpen, onCancelCloseDownloads,
    elevationQueue, onResolveElevation,
    confirmQueue, onResolveConfirm,
    discardSuspendTarget, onCancelDiscardSuspend, onConfirmDiscardSuspend,
    cloneSource, onCancelClone, onConfirmClone,
    sendTextTarget, onCancelSendText, onConfirmSendText,
    pluginDialogs, findRouteView, renderPluginView,
    findVM, onCopy, onRefresh, onToast,
  } = props
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  // Both dialogs take their defaults from the display adapters and existing VMs.
  const hostKnown = !!state && !state.host.probing && !state.vms_loading

  return (
    <>
      {showWizard && hostKnown && (
        <Suspense fallback={null}>
          <CreateWizard
            locale={locale}
            host={state.host}
            drivers={wizardDrivers}
            fixedModeSupported={fixedModeSupported}
            captureSupported={state.runtime_capture_supported}
            initialDriverID={!state.active_runtime && hasStambhaRuntime(state.runtimes) ? STAMBHA_DRIVER_ID : undefined}
            tasks={tasks}
            draft={wizardDraft}
            autoInstallers={autoInstallers}
            onCancelTask={api.CancelTask}
            onClose={onCloseWizard}
            onDriverCreated={onDriverCreated}
            onSubmit={onSubmitCreate}
          />
        </Suspense>
      )}

      {driverSettings && (
        <Suspense fallback={null}>
          <DriverSettingsDialog runnerReady={props.runnerReady} key={driverSettings.key} locale={locale} settings={driverSettings}
            onClose={onCloseSettings} onSaved={onSavedSettings} />
        </Suspense>
      )}

      {showSettings && hostKnown && selectedIsMacOS && selectedVM && detail?.name === selectedVM.name && (
        <Suspense fallback={null}>
          <SettingsModal
            key={vmRefKey(selectedVM)}
            locale={locale}
            detail={detail}
            driverID={selectedVM.driver_id ?? ''}
            stats={latestVMStats(selectedVM.driver_id ?? '', detail.name)}
            host={state.host}
            fixedModeSupported={fixedModeSupported}
            diskCacheSupported={diskCacheSupported}
            aspectLockSupported={aspectLockSupported}
            optimizations={state.optimizations}
            running={effectiveState === 'running'}
            onCopy={onCopy}
            onDiskChanged={() => onRefresh(true)}
            onOpenAffinity={() => onOpenAffinity({ name: detail.name, driverID: selectedVM.driver_id ?? '' })}
            affinityVersion={affinityVersion}
            onHostChanged={onRefresh}
            onToast={onToast}
            onClose={onCloseSettings}
            onSaved={onSavedSettings}
          />
        </Suspense>
      )}

      {affinityTarget && state && (
        <Suspense fallback={null}>
          <AffinityDialog
            locale={locale}
            vmName={affinityTarget.name}
            driverID={affinityTarget.driverID}
            vcpus={detail?.name === affinityTarget.name ? detail.cpus : 4}
            host={state.host}
            globalAutoPin={state.config.auto_pin_pcores}
            onClose={onCloseAffinity}
            onApplied={onAffinityApplied}
          />
        </Suspense>
      )}

      {updateConfirming && (
        <Modal
          title={tr('updateConfirmTitle', { v: updateLatest })}
          closeLabel={tr('close')}
          onClose={onCancelInstallUpdate}
        >
          <div className="stack-2" style={{ padding: 'var(--sp-4)', fontSize: 'var(--fs-13)', color: 'var(--text-2)' }}>
            <p style={{ margin: 0 }}>{tr('updateConfirmBody', { n: runningVMCount })}</p>
            {state?.host.needs_cold_reboot_workaround && <p style={{ margin: 0 }}>{tr('updateConfirmWin10')}</p>}
          </div>
          <div className="dialog-foot">
            <span />
            <span className="hstack">
              <Button variant="ghost" onClick={onCancelInstallUpdate}>{tr('cancel')}</Button>
              <Button variant="primary" onClick={onConfirmInstallUpdate}>{tr('updateRestart')}</Button>
            </span>
          </div>
        </Modal>
      )}

      {deleteTarget && (
        <DeleteDialog
          locale={locale}
          name={findVM(deleteTarget)?.name ?? deleteTarget}
          onCancel={onCancelDelete}
          onConfirm={onConfirmDelete}
        />
      )}

      {closeDownloadsOpen && (
        <ConfirmDialog
          title={tr('closeDownloadsTitle')}
          description={tr('closeDownloadsDesc')}
          cancelLabel={tr('cancel')}
          confirmLabel={tr('closeDownloadsConfirm')}
          onCancel={onCancelCloseDownloads}
          onConfirm={() => { onCancelCloseDownloads(); void api.QuitApp() }}
        />
      )}

      {elevationQueue.length > 0 && (
        <ElevationDialog
          key={elevationQueue[0].id}
          locale={locale}
          request={elevationQueue[0]}
          onResolve={(approved) => onResolveElevation(elevationQueue[0].id, approved)}
        />
      )}

      {confirmQueue.length > 0 && (
        <HostConfirmDialog
          key={confirmQueue[0].id}
          locale={locale}
          request={confirmQueue[0]}
          onResolve={(approved, durationMinutes, untilPhaseExit) => onResolveConfirm(confirmQueue[0].id, approved, durationMinutes, untilPhaseExit)}
        />
      )}

      {discardSuspendTarget && (() => {
        const targetVM = findVM(discardSuspendTarget)
        const targetName = targetVM?.name ?? discardSuspendTarget
        return (
          <ConfirmDialog
            title={tr('discardSuspendTitle', { name: displayNames[targetVM ? vmRefKey(targetVM) : targetName] || targetName })}
            description={tr('discardSuspendDesc')}
            cancelLabel={tr('cancel')}
            confirmLabel={tr('discardSuspendConfirm')}
            onCancel={onCancelDiscardSuspend}
            onConfirm={onConfirmDiscardSuspend}
          />
        )
      })()}

      {cloneSource && (
        <CloneDialog
          locale={locale}
          sourceName={cloneSource.name}
          defaultCloneName={`${cloneSource.name}-clone`}
          onCancel={onCancelClone}
          onConfirm={onConfirmClone}
        />
      )}

      {sendTextTarget && (() => {
        const sendVM = findVM(sendTextTarget)
        const sendName = sendVM?.name ?? sendTextTarget
        return (
          <SendTextDialog
            locale={locale}
            vmName={sendName}
            guestToolsConnected={Boolean(latestVMStats(sendVM?.driver_id ?? '', sendName)?.guest_tools_connected ?? (selectedIsMacOS ? detail?.guest_tools_connected : false))}
            onCancel={onCancelSendText}
            onConfirm={(text) => onConfirmSendText(sendVM ? vmRefKey(sendVM) : sendTextTarget, sendVM?.driver_id ?? '', sendName, text)}
          />
        )
      })()}

      {/* Every open dialog stays mounted so the ones underneath keep their state. */}
      {pluginDialogs.map((route) => {
        const view = findRouteView(route)
        return view && renderPluginView(route, view, true)
      })}
    </>
  )
}
