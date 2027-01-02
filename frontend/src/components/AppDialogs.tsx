import React, { Suspense, lazy } from 'react'
import { DeleteDialog } from './DeleteDialog'
import { ElevationDialog } from './ElevationDialog'
import { HostConfirmDialog } from './HostConfirmDialog'
import { CloneDialog } from './CloneDialog'
import { FyRunMigrateDialog } from './FyRunMigrateDialog'
import { SendTextDialog } from './SendTextDialog'
import { I18nKey, t } from '../i18n'
import { useAppContext } from '../lib/appContext'
import { hasStambhaRuntime, STAMBHA_DRIVER_ID } from '../lib/endpoints'
import { hasFyRunMacOSRuntime, isFyRunMacOSActive } from '../lib/runtimeStatus'
import type { DriverSettings } from '../lib/driverSettings'
import { latestVMStats } from '../lib/vmStats'
import { vmRefKey } from '../lib/vmRef'
import { Button } from '../ui/controls'
import { ConfirmDialog, Modal } from '../ui/dialog'
import { api } from '../wails'

const CreateWizard = lazy(() => import('./CreateWizard').then((m) => ({ default: m.CreateWizard })))
const DriverSettingsDialog = lazy(() => import('./DriverSettingsDialog').then((m) => ({ default: m.DriverSettingsDialog })))
const SettingsModal = lazy(() => import('./SettingsModal').then((m) => ({ default: m.SettingsModal })))
const AffinityDialog = lazy(() => import('./AffinityDialog').then((m) => ({ default: m.AffinityDialog })))

interface AppDialogsProps {
  diskCacheSupported: boolean
  aspectLockSupported: boolean
  runningVMCount: number
  runnerReady: boolean
  driverSettings?: DriverSettings
  onCloseSettings: () => void
}

export const AppDialogs: React.FC<AppDialogsProps> = ({
  diskCacheSupported, aspectLockSupported, runningVMCount, runnerReady, driverSettings, onCloseSettings,
}) => {
  const {
    locale, state, detail, selectedVM, selectedIsMacOS, effectiveState, fixedModeSupported,
    tasks, displayNames, actions, wizard, streams, update, plugins, renderPluginView,
    findVM, setSelected, copy, refresh, pushToast, fail, typeText,
  } = useAppContext()
  const { affinityTarget, deleteTarget, discardSuspendTarget, cloneSource, sendTextTarget, fyrunMigrateTarget } = actions
  const { elevationQueue, confirmQueue } = streams
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  const onSavedSettings = (immediate?: boolean) => {
    onCloseSettings()
    pushToast({ kind: 'ok', title: tr(effectiveState === 'running' && !immediate ? 'toastSavedNextStart' : 'toastSaved') })
    void refresh(true)
  }
  const closeDownloads = () => streams.setCloseDownloadsOpen(false)
  // Both dialogs take their defaults from the display adapters and existing VMs.
  const hostKnown = !!state && !state.host?.probing && !state.vms_loading
  const fyrunEngine = isFyRunMacOSActive(state?.runtimes, state?.active_runtime, state?.fyrun)
  const hasMacOSRuntime = !!state?.active_runtime || hasFyRunMacOSRuntime(state?.runtimes, state?.fyrun)

  return (
    <>
      {wizard.showWizard && hostKnown && (
        <Suspense fallback={null}>
          <CreateWizard
            locale={locale}
            host={state.host}
            drivers={wizard.wizardDrivers}
            fixedModeSupported={fixedModeSupported}
            captureSupported={state.runtime_capture_supported}
            physicalDiskSupported={diskCacheSupported}
            initialDriverID={!hasMacOSRuntime && hasStambhaRuntime(state.runtimes) ? STAMBHA_DRIVER_ID : undefined}
            tasks={tasks}
            draft={wizard.wizardDraft}
            autoInstallers={plugins.autoInstallers}
            onCancelTask={api.CancelTask}
            onClose={wizard.closeWizard}
            onDriverCreated={(driverID, name) => {
              pushToast({ kind: 'ok', title: tr('toastCreated', { name }) })
              void refresh().then(() => setSelected(vmRefKey({ driver_id: driverID, name })))
            }}
            onSubmit={wizard.submitCreate}
          />
        </Suspense>
      )}

      {driverSettings && (
        <Suspense fallback={null}>
          <DriverSettingsDialog runnerReady={runnerReady} key={driverSettings.key} locale={locale} settings={driverSettings}
            onClose={onCloseSettings} onSaved={onSavedSettings} />
        </Suspense>
      )}

      {actions.showSettings && hostKnown && selectedIsMacOS && selectedVM && detail?.name === selectedVM.name && (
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
            fyrunEngine={fyrunEngine}
            optimizations={state.optimizations}
            running={effectiveState === 'running'}
            onCopy={copy}
            onDiskChanged={() => refresh(true)}
            onOpenAffinity={() => actions.setAffinityTarget({ name: detail.name, driverID: selectedVM.driver_id ?? '' })}
            affinityVersion={actions.affinityVersion}
            onHostChanged={refresh}
            onToast={pushToast}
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
            onClose={() => actions.setAffinityTarget(null)}
            onApplied={(st) => {
              actions.setAffinityTarget(null)
              actions.setAffinityVersion((v) => v + 1)
              const count = st.effective_cpus?.length ?? 0
              const mask = st.live_mask_hex || st.effective_mask_hex || '0x0'
              pushToast({ kind: 'ok', title: st.running ? tr('toastAffinityApplied', { count, mask }) : tr('toastAffinitySaved') })
              void refresh()
            }}
          />
        </Suspense>
      )}

      {update.confirming && (
        <Modal
          title={tr('updateConfirmTitle', { v: update.info?.latest ?? '' })}
          closeLabel={tr('close')}
          onClose={update.cancelInstall}
        >
          <div className="stack-2" style={{ padding: 'var(--sp-4)', fontSize: 'var(--fs-13)', color: 'var(--text-2)' }}>
            <p style={{ margin: 0 }}>{tr('updateConfirmBody', { n: runningVMCount })}</p>
            {state?.host.needs_cold_reboot_workaround && <p style={{ margin: 0 }}>{tr('updateConfirmWin10')}</p>}
          </div>
          <div className="dialog-foot">
            <span />
            <span className="hstack">
              <Button variant="ghost" onClick={update.cancelInstall}>{tr('cancel')}</Button>
              <Button variant="primary" onClick={update.confirmInstall}>{tr('updateRestart')}</Button>
            </span>
          </div>
        </Modal>
      )}

      {deleteTarget && (
        <DeleteDialog
          locale={locale}
          name={findVM(deleteTarget)?.name ?? deleteTarget}
          onCancel={() => actions.setDeleteTarget(null)}
          onConfirm={actions.confirmDelete}
        />
      )}

      {streams.closeDownloadsOpen && (
        <ConfirmDialog
          title={tr('closeDownloadsTitle')}
          description={tr('closeDownloadsDesc')}
          cancelLabel={tr('cancel')}
          confirmLabel={tr('closeDownloadsConfirm')}
          onCancel={closeDownloads}
          onConfirm={() => { closeDownloads(); void api.QuitApp() }}
        />
      )}

      {elevationQueue.length > 0 && (
        <ElevationDialog
          key={elevationQueue[0].id}
          locale={locale}
          request={elevationQueue[0]}
          onResolve={(approved) => streams.resolveElevation(elevationQueue[0].id, approved)}
        />
      )}

      {confirmQueue.length > 0 && (
        <HostConfirmDialog
          key={confirmQueue[0].id}
          locale={locale}
          request={confirmQueue[0]}
          onResolve={(approved, durationMinutes, untilPhaseExit) => streams.resolveConfirm(confirmQueue[0].id, approved, durationMinutes, untilPhaseExit)}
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
            onCancel={() => actions.setDiscardSuspendTarget(null)}
            onConfirm={actions.confirmDiscardSuspend}
          />
        )
      })()}

      {cloneSource && (
        <CloneDialog
          locale={locale}
          sourceName={cloneSource.name}
          defaultCloneName={`${cloneSource.name}-clone`}
          onCancel={() => actions.setCloneSource(null)}
          onConfirm={actions.confirmClone}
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
            onCancel={() => actions.setSendTextTarget(null)}
            onConfirm={(text) => {
              actions.setSendTextTarget(null)
              typeText(sendVM ? vmRefKey(sendVM) : sendTextTarget, sendVM?.driver_id ?? '', sendName, text)
            }}
          />
        )
      })()}

      {fyrunMigrateTarget && (
        <FyRunMigrateDialog
          locale={locale}
          name={fyrunMigrateTarget.name}
          displayName={displayNames[vmRefKey({ name: fyrunMigrateTarget.name, driver_id: fyrunMigrateTarget.driverID })]}
          autoStart={fyrunMigrateTarget.autoStart}
          onClose={() => actions.setFyrunMigrateTarget(null)}
          onMigrated={(startAfter) => {
            const target = fyrunMigrateTarget
            actions.setFyrunMigrateTarget(null)
            pushToast({ kind: 'ok', title: tr('toastFyRunMigrated', { name: target.name }) })
            void refresh(true)
            if (startAfter) {
              void actions.runVMAction(
                vmRefKey({ name: target.name, driver_id: target.driverID }),
                'start',
                () => api.StartVM(target.driverID, target.name),
              )
            }
          }}
          onRolledBack={() => {
            pushToast({ kind: 'ok', title: tr('toastFyRunRolledBack', { name: fyrunMigrateTarget.name }) })
            void refresh(true)
          }}
          onError={fail}
        />
      )}

      {/* Every open dialog stays mounted so the ones underneath keep their state. */}
      {plugins.pluginViewState.dialogs.map((route) => {
        const view = plugins.findRouteView(route)
        return view && renderPluginView(route, view, true)
      })}
    </>
  )
}
