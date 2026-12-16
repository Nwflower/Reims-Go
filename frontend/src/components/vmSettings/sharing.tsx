import * as Alert from '@radix-ui/react-alert-dialog'
import { FolderPlus, Trash2 } from 'lucide-react'
import React, { useEffect, useRef, useState } from 'react'
import { I18nKey, isLinuxHost, parseAppError, t } from '../../i18n'
import { DriveShareSettings, Locale, SharedFolderInfo, SharedFolderMode, SharedFolderSettings, VMDetail } from '../../types'
import { Button, IconButton } from '../../ui/controls'
import { Segmented, SetGroup, SetRow, SetValue, Switch } from '../../ui/settings'
import { api } from '../../wails'

/** Windows drives shared with the VM. */
export function useDriveShares(vm: string) {
  const [driveSettings, setDriveSettings] = useState<DriveShareSettings | null>(null)
  const [driveBusy, setDriveBusy] = useState(false)
  const driveBusyRef = useRef(false)
  const [driveErr, setDriveErr] = useState('')
  const activeVMNameRef = useRef(vm)
  activeVMNameRef.current = vm

  useEffect(() => {
    let active = true
    setDriveSettings(null)
    setDriveErr('')
    api.GetVMDriveShareSettings(vm)
      .then((settings) => { if (active) setDriveSettings(settings) })
      .catch((e) => { if (active) setDriveErr(parseAppError(e).summary) })
    return () => { active = false }
  }, [vm])

  const updateDriveShares = async (enabled: boolean, selected: string[]) => {
    if (driveBusyRef.current || !driveSettings) return
    driveBusyRef.current = true
    setDriveBusy(true)
    setDriveErr('')
    try {
      const next = await api.SetVMDriveShareSettings(vm, enabled, selected)
      if (activeVMNameRef.current === vm) setDriveSettings(next)
    } catch (e) {
      if (activeVMNameRef.current === vm) setDriveErr(parseAppError(e).summary)
    } finally {
      driveBusyRef.current = false
      setDriveBusy(false)
    }
  }

  const selectedDrives = () => (driveSettings?.drives ?? []).filter((d) => d.selected).map((d) => d.drive)

  return { driveSettings, driveBusy, driveErr, updateDriveShares, selectedDrives }
}

/** Single folders shared with the VM. */
export function useSharedFolders(vm: string, locale: Locale) {
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  const [folderSettings, setFolderSettings] = useState<SharedFolderSettings | null>(null)
  const [folderBusy, setFolderBusy] = useState(false)
  const folderBusyRef = useRef(false)
  const folderOpSeqRef = useRef(0)
  const [folderErr, setFolderErr] = useState('')
  const [confirmRWFolder, setConfirmRWFolder] = useState<SharedFolderInfo | null>(null)
  const activeVMNameRef = useRef(vm)
  activeVMNameRef.current = vm

  useEffect(() => {
    let active = true
    folderOpSeqRef.current += 1
    folderBusyRef.current = false
    setFolderBusy(false)
    setFolderSettings(null)
    setFolderErr('')
    setConfirmRWFolder(null)
    api.GetVMSharedFolderSettings(vm)
      .then((settings) => { if (active) setFolderSettings(settings) })
      .catch((e) => { if (active) setFolderErr(formatFolderError(e)) })
    return () => { active = false }
  }, [vm])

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

  const runFolderOp = async (op: (vm: string) => Promise<SharedFolderSettings | null>) => {
    if (folderBusyRef.current || !folderSettings) return
    const opSeq = ++folderOpSeqRef.current
    folderBusyRef.current = true
    setFolderBusy(true)
    setFolderErr('')
    try {
      const next = await op(vm)
      if (next && activeVMNameRef.current === vm && folderOpSeqRef.current === opSeq) {
        setFolderSettings(next)
      }
    } catch (e) {
      if (activeVMNameRef.current === vm && folderOpSeqRef.current === opSeq) {
        setFolderErr(formatFolderError(e))
      }
    } finally {
      if (folderOpSeqRef.current === opSeq) {
        folderBusyRef.current = false
        setFolderBusy(false)
      }
    }
  }

  const handleAddFolder = () => runFolderOp(async (vm) => {
    const picked = await api.PickDirectory(tr('folderSharePickTitle'))
    if (!picked || activeVMNameRef.current !== vm) return null
    return api.AddVMSharedFolder(vm, picked)
  })

  const updateFolderMode = (folderID: string, mode: SharedFolderMode) =>
    runFolderOp((vm) => api.SetVMSharedFolderMode(vm, folderID, mode))

  const handleRemoveFolder = (folderID: string) =>
    runFolderOp((vm) => api.RemoveVMSharedFolder(vm, folderID))

  return {
    folderSettings, folderBusy, folderErr, confirmRWFolder, setConfirmRWFolder, formatFolderIssue,
    handleAddFolder, updateFolderMode, handleRemoveFolder,
  }
}

interface SectionProps<State> {
  locale: Locale
  detail: VMDetail
  state: State
  /** Version of the connected Guest Tools agent, 0 when none is connected. */
  toolsVersion: number
}

export const DriveShareSection: React.FC<SectionProps<ReturnType<typeof useDriveShares>>> = ({ locale, detail, state, toolsVersion }) => {
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  const { driveSettings, driveBusy, driveErr, updateDriveShares, selectedDrives } = state
  return (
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
        toolsVersion > 0 &&
        toolsVersion < driveSettings.required_agent_version && (
          <div className="notice">{tr('driveShareNeedsTools', { version: driveSettings.required_agent_version })}</div>
        )}
      {/* Drives are only worth choosing once sharing is on. */}
      {driveSettings?.enabled && driveSettings.drives.map((drive) => {
        const hostLabel = isLinuxHost() ? (locale === 'zh-CN' ? '宿主磁盘' : 'Host disk') : 'Windows'
        const title = `${hostLabel} (${drive.drive}:)`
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
  )
}

export const SharedFolderSection: React.FC<SectionProps<ReturnType<typeof useSharedFolders>>> = ({ locale, detail, state, toolsVersion }) => {
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  const { folderSettings, folderBusy, folderErr, setConfirmRWFolder, formatFolderIssue, handleAddFolder, updateFolderMode, handleRemoveFolder } = state
  return (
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
        toolsVersion > 0 &&
        toolsVersion < folderSettings.required_agent_version && (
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
  )
}

/** Asks before the VM may change files in a shared folder. */
export const WritableFolderDialog: React.FC<{ locale: Locale; state: ReturnType<typeof useSharedFolders> }> = ({ locale, state }) => {
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  const { confirmRWFolder, setConfirmRWFolder, updateFolderMode } = state
  if (!confirmRWFolder) return null
  return (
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
  )
}
