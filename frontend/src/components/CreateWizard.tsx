import { Play } from 'lucide-react'
import React, { useState } from 'react'
import { type I18nKey, t } from '../i18n'
import { driverRunnerReady, isMacOSDriver } from '../lib/endpoints'
import { defaultGuestDriver } from '../lib/guestDrivers'
import { taskDetail, taskStep, taskStopAction, taskTitle } from '../lib/tasks'
import type {
  AutoInstallerProviderView, AutoInstallStartRequest, CreateOpts, DriverSummary, HostReport, Locale, ProvisionRequest, Task,
} from '../types'
import { Button } from '../ui/controls'
import { Modal } from '../ui/dialog'
import { ARMNetwork } from './ARMNetwork'
import { AppleSLAConfirmDialog } from './AppleSLAConfirmDialog'
import { WizardSourceStep } from './createWizard/WizardSourceStep'
import { WizardSummaryStep } from './createWizard/WizardSummaryStep'
import { useDriverCatalogWizard } from './createWizard/useDriverCatalogWizard'
import { useLegacyMacOSWizard } from './createWizard/useLegacyMacOSWizard'
import { useWizardForm } from './createWizard/useWizardForm'
import { SUMMARY_STEP, type WizardDraft } from './createWizard/wizardDefaults'

/** Reopen the wizard where the user left it (e.g. after a failed create). */
export type { WizardDraft }

interface Props {
  locale: Locale
  host: HostReport
  drivers: DriverSummary[]
  fixedModeSupported?: boolean
  captureSupported?: boolean
  physicalDiskSupported?: boolean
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

export const CreateWizard: React.FC<Props> = ({
  locale, host, drivers, fixedModeSupported = false, captureSupported = false,
  physicalDiskSupported = false, initialDriverID, tasks = [], draft, autoInstallers = [],
  onCancelTask, onClose, onDriverCreated, onSubmit,
}) => {
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  const [driverID, setDriverID] = useState(() => {
    if (!draft && initialDriverID && drivers.some((d) => d.id === initialDriverID)) return initialDriverID
    const source = draft?.restoreImage ? 'ipsw' : draft?.opts ? 'offline' : undefined
    return defaultGuestDriver(drivers, host, source)?.id ?? ''
  })
  const activeDriver = drivers.find((d) => d.id === driverID)
  const runnerReady = driverRunnerReady(driverID, host)
  const legacyDriver = !!activeDriver && isMacOSDriver(activeDriver.id)
  const form = useWizardForm({ host, locale, driverID, fixedModeSupported, captureSupported, draft })
  const { opts, err, setErr } = form
  const mac = useLegacyMacOSWizard({
    driverID: legacyDriver ? driverID : undefined, form, locale, host, tasks, draft,
    fixedModeSupported, captureSupported, autoInstallers, onSubmit,
  })
  const catalog = useDriverCatalogWizard({
    activeDriver: legacyDriver ? undefined : activeDriver, form, locale, host, tasks, draft,
    onCancelTask, onClose, onDriverCreated,
  })
  const { step, slaConfirmOpen, willStart, totalIssues } = mac
  const { driverCreating, restoreTask, canceling } = catalog
  const modalTitle = legacyDriver ? `${tr('wizardTitle')}  ${step} / ${SUMMARY_STEP}` : tr('wizardTitle')

  const selectDriver = (id: string) => {
    if (id === driverID) return
    setDriverID(id)
    catalog.reset()
    mac.back()
    setErr('')
  }

  return (
    <>
      <Modal
        className="wizard-dialog v2-wizard-dialog"
        title={modalTitle}
        closeLabel={tr('close')}
        dismissable={!driverCreating && !slaConfirmOpen}
        onClose={onClose}
      >
        {restoreTask && (
          <div className="notice wizard-pinned wizard-restore-progress">
            <div className="hstack">
              <span role="status">{taskTitle(locale, restoreTask)}</span>
              {restoreTask.percent >= 0 && <span className="mono tnum">{Math.round(restoreTask.percent)}%</span>}
            </div>
            <progress aria-label={taskTitle(locale, restoreTask)} max={100} value={restoreTask.percent >= 0 ? restoreTask.percent : undefined} />
            <div className="muted">{[taskStep(locale, restoreTask), taskDetail(restoreTask)].filter(Boolean).join(' · ') || tr('creatingPreparing')}</div>
          </div>
        )}
        {err && (
          <div className={err === tr('toastCreateCanceled', { name: opts.name.trim() }) ? 'notice wizard-pinned' : 'notice notice-error wizard-pinned'} role="alert">{err}</div>
        )}
        <div className="dialog-body v2-wiz-body">
          {!runnerReady && !driverCreating && <div className="notice notice-warn" role="status">{tr('diagFindingNivfoldDesc')}</div>}

          <div key={step} className="step-anim">
            {step === 1 || !legacyDriver ? (
              <>
                <WizardSourceStep
                  {...mac.source} {...catalog.source}
                  locale={locale} host={host} drivers={drivers} driverID={driverID}
                  activeDriver={activeDriver} legacyDriver={legacyDriver}
                  tasks={tasks} draft={draft} opts={opts} onPatchOpts={form.patch}
                  onSelectDriver={selectDriver} onCancelTask={onCancelTask} onErr={setErr}
                />
                {catalog.source.armMode === 'ipsw' && (
                  <ARMNetwork name={opts.name.trim()} locale={locale} disabled={driverCreating} onDraft={catalog.setArmUplink} />
                )}
              </>
            ) : (
              <WizardSummaryStep {...mac.summary} locale={locale} host={host} physicalDiskSupported={physicalDiskSupported} onBackToSource={mac.back} />
            )}
          </div>
        </div>

        <div className="dialog-foot v2-wiz-foot">
          {legacyDriver && step === SUMMARY_STEP ? (
            <Button variant="ghost" onClick={mac.back}>{tr('back')}</Button>
          ) : <span />}

          {restoreTask && (
            <Button
              variant="ghost"
              busy={canceling}
              disabled={canceling}
              onClick={catalog.cancelRestore}
            >
              {taskStopAction(locale, restoreTask).label}
            </Button>
          )}

          {!legacyDriver ? (
            <Button
              variant="primary"
              busy={driverCreating}
              disabled={!runnerReady || catalog.createBlocked}
              onClick={catalog.createWithDriver}
            >
              {tr('createNow')}
            </Button>
          ) : step < SUMMARY_STEP ? (
            <Button variant="primary" disabled={mac.dependencyBusy} onClick={mac.review}>
              {tr('next')}
            </Button>
          ) : (
            <Button
              variant="primary"
              icon={willStart ? <Play size={13} aria-hidden="true" /> : undefined}
              disabled={mac.createBlocked || (!!opts.physical_disk_id && !physicalDiskSupported)}
              title={totalIssues > 0 ? tr('issuesCount', { n: totalIssues }) : tr('createStartedHint')}
              onClick={mac.handleCreate}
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
          onCancel={mac.cancelSLA}
          onConfirm={mac.confirmSLA}
        />
      )}
    </>
  )
}
