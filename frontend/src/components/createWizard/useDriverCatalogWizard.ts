import { useEffect, useRef, useState } from 'react'
import { parseAppError, t } from '../../i18n'
import { ARM64_RESTORE_DRIVER_IDS, STAMBHA_DRIVER_ID } from '../../lib/endpoints'
import {
  distroDownloadModeKey, filterDistributionsForModes, findDistroDownloadTask, isAndroidDriver,
  mapDistroDownloadToOptions, mergeDriverPlanOptions, restoreImageField,
} from '../../lib/guestDrivers'
import { findRunningRestoreTask } from '../../lib/tasks'
import type { CreatePlan, Distribution, DriverSummary, HostReport, Locale, Task } from '../../types'
import { api } from '../../wails'
import type { WizardForm } from './useWizardForm'
import type { WizardDraft } from './wizardDefaults'

interface CatalogWizardParams {
  activeDriver?: DriverSummary
  form: WizardForm
  locale: Locale
  host: HostReport
  tasks: Task[]
  draft?: WizardDraft | null
  onCancelTask: (id: string) => Promise<void>
  onClose: () => void
  onDriverCreated: (driverID: string, name: string) => void
}

function useDriverCatalog({ activeDriver, form, tasks, draft }: CatalogWizardParams) {
  const { setOpts, touched } = form
  const driverID = activeDriver?.id
  const [driverOpts, setDriverOpts] = useState<Record<string, unknown>>(() =>
    driverID && ARM64_RESTORE_DRIVER_IDS.includes(driverID) && draft?.restoreImage ? { restore_ipsw: draft.restoreImage.path } : {})
  const [distributions, setDistributions] = useState<Distribution[]>([])
  const [driverPlan, setDriverPlan] = useState<CreatePlan | null>(null)
  const selectedDistro = typeof driverOpts.distro === 'string' ? driverOpts.distro : ''
  const distroModeKey = distroDownloadModeKey(driverPlan?.supported_source_modes)
  const distroTask = activeDriver && selectedDistro ? findDistroDownloadTask(tasks, selectedDistro, distroModeKey) : undefined
  const applied = useRef<{ distro: string; key: string; fields: string[] } | null>(null)

  useEffect(() => {
    if (!driverID || !activeDriver?.capabilities?.includes('create_plan')) {
      setDriverPlan(null)
      return
    }
    let active = true
    api.GetCreatePlan({ driver_id: driverID, source_mode: '', macos_version: '', distro: selectedDistro })
      .then((plan) => {
        if (!active || !plan) return
        setDriverPlan(plan)
        if (!touched.current.has('name') && plan.recommended_name) {
          setOpts((prev) => ({ ...prev, name: plan.recommended_name }))
        }
        setDriverOpts((prev) => mergeDriverPlanOptions(prev, plan))
      })
      .catch((e) => console.warn('[wizard] GetCreatePlan (driver) failed:', e))
    return () => { active = false }
  }, [driverID, activeDriver, selectedDistro, touched, setOpts])

  useEffect(() => {
    if (isAndroidDriver(activeDriver) || !activeDriver?.create_schema?.properties?.distro) {
      setDistributions([])
      return
    }
    let active = true
    api.ListDistributions()
      .then((list) => {
        if (!active) return
        const filtered = filterDistributionsForModes(list ?? [], driverPlan?.supported_source_modes)
        setDistributions(filtered)
        if (filtered.length > 0) {
          setDriverOpts((prev) => (prev.distro ? prev : { ...prev, distro: filtered[0].id }))
        }
      })
      .catch((e) => console.warn('[wizard] ListDistributions failed:', e))
    return () => { active = false }
  }, [activeDriver, driverPlan?.supported_source_modes])

  // A completed download populates its schema fields once. Clear those paths when the
  // distribution changes, before applying any completed task for the new selection.
  useEffect(() => {
    const previous = applied.current
    if (previous && previous.distro !== selectedDistro) {
      applied.current = null
      setDriverOpts((prev) => {
        const next = { ...prev }
        for (const field of previous.fields) {
          if (next[field] !== '') delete next[field]
        }
        return next
      })
    }
    if (distroTask?.status !== 'done' || !distroTask.result) return
    const key = `${distroTask.id}:${distroTask.updated_at}`
    if (applied.current?.key === key) return
    const mapped = mapDistroDownloadToOptions(distroTask.result, activeDriver?.create_schema?.properties)
    const fields = Object.keys(mapped)
    if (fields.length === 0) return
    applied.current = { distro: selectedDistro, key, fields }
    setDriverOpts((prev) => ({ ...prev, ...mapped }))
  }, [distroTask, selectedDistro, activeDriver])

  const resetCatalog = () => {
    applied.current = null
    setDriverOpts({})
    setDriverPlan(null)
    setDistributions([])
  }

  return {
    driverOpts, resetCatalog,
    source: {
      driverOpts, onDriverOpts: setDriverOpts, distributions, distroTask,
      distroBootModes: driverPlan?.supported_source_modes ?? [],
      driverReadinessWarn: driverPlan?.host_ready === false ? driverPlan.host_readiness_reason : '',
    },
  }
}

export function useDriverCatalogWizard(params: CatalogWizardParams) {
  const { activeDriver, form, locale, host, tasks, onCancelTask, onClose, onDriverCreated } = params
  const { opts, setErr } = form
  const driverID = activeDriver?.id
  const catalog = useDriverCatalog(params)
  const { driverOpts } = catalog
  const [armMode, setArmMode] = useState<'ipsw' | 'manual'>('ipsw')
  const [armUplink, setArmUplink] = useState<string | null>('')
  const [restorePath, setRestorePath] = useState('')
  const [driverCreating, setDriverCreating] = useState(false)
  const [canceling, setCanceling] = useState(false)
  const armImageTask = [...tasks].reverse().find((task) => task.installer_kind === 'arm-ipsw')
  const armInstall = driverID === STAMBHA_DRIVER_ID && activeDriver?.create_schema?.properties?.restore_ipsw
    ? armMode : undefined
  const hiddenFields = armInstall === 'ipsw'
    ? ['boot_volume', 'usb_image', 'media_bus', 'raw_disk', 'stela_args']
    : armInstall === 'manual' ? ['restore_ipsw', 'development_restore'] : []
  const restoreField = activeDriver && restoreImageField(activeDriver, host)

  const reset = () => {
    catalog.resetCatalog()
    setArmMode('ipsw')
    setArmUplink('')
    setRestorePath('')
  }

  const createBlocked = !activeDriver || !opts.name.trim() || driverCreating || (!!restoreField && !restorePath.trim()) ||
    (armInstall === 'ipsw' && (armUplink === null || !String(driverOpts.restore_ipsw ?? '').trim()))

  /** Do not submit an incomplete bridge selection as an implicit NAT request. */
  const createWithDriver = async () => {
    if (!driverID || createBlocked) return
    const name = opts.name.trim()
    setDriverCreating(true)
    setErr('')
    try {
      const options = { ...driverOpts }
      if (armInstall === 'ipsw' && armUplink) options.bridge_uplink = armUplink
      for (const key of hiddenFields) delete options[key]
      if (restoreField) options[restoreField] = restorePath.trim()
      await api.CreateVMWithDriver({ driver_id: driverID, name, dir: driverID === STAMBHA_DRIVER_ID ? '' : opts.dir, options })
      onDriverCreated(driverID, name)
      onClose()
    } catch (e) {
      const message = parseAppError(e).summary
      setErr(/\bcontext canceled\b/i.test(message) ? t(locale, 'toastCreateCanceled', { name }) : message)
    } finally {
      setCanceling(false)
      setDriverCreating(false)
    }
  }

  const restoreTask = driverCreating && driverID ? findRunningRestoreTask(tasks, driverID, opts.name) : undefined
  const cancelRestore = async () => {
    if (!restoreTask) return
    setCanceling(true)
    try { await onCancelTask(restoreTask.id) }
    catch (e) { setErr(parseAppError(e).summary); setCanceling(false) }
  }

  return {
    reset, driverCreating, createBlocked, createWithDriver, restoreTask, canceling, cancelRestore, setArmUplink,
    source: {
      ...catalog.source, restoreField, restorePath, driverCreating, armImageTask, armMode: armInstall, hiddenFields,
      onArmMode: (mode: 'ipsw' | 'manual') => { setArmMode(mode); setErr('') },
      onRestorePath: setRestorePath,
    },
  }
}
