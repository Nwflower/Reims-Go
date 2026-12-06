import * as Alert from '@radix-ui/react-alert-dialog'
import { History, Plus, RotateCcw, Trash } from 'lucide-react'
import React, { useEffect, useState } from 'react'
import { I18nKey, t } from '../../i18n'
import { formatShortTime } from '../../lib/format'
import { DiskSnapshot, Locale } from '../../types'
import { api } from '../../wails'
import { Button, IconButton, Tip } from '../../ui/controls'
import { HostIcon } from '../../ui/themeVisuals'

interface Props {
  locale: Locale
  driverID: string
  name: string
  state: string
  /** False while the VM has no restore points to manage. */
  shown: boolean
  /** Restore points only change while the VM is stopped. */
  locked: boolean
  onToast: (title: string) => void
  onError: (title: string, e: unknown) => void
}

/** The VM's offline restore points (snapshot_flow.go). */
export const SnapshotSection: React.FC<Props> = ({ locale, driverID, name, state, shown, locked, onToast, onError }) => {
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  const [snapshots, setSnapshots] = useState<DiskSnapshot[]>([])
  const [creatingSnap, setCreatingSnap] = useState(false)
  const [snapDraft, setSnapDraft] = useState('')
  const [snapBusy, setSnapBusy] = useState('')
  const [restoreTarget, setRestoreTarget] = useState<string | null>(null)

  const loadSnapshots = () => {
    if (!shown) { setSnapshots([]); return }
    api.ListSnapshots(driverID, name)
      .then((list) => setSnapshots(list ?? []))
      .catch((e) => {
        console.warn('[snapshots] ListSnapshots failed:', driverID, name, e)
        setSnapshots([])
      })
  }
  useEffect(() => {
    setCreatingSnap(false)
    setSnapDraft('')
    setRestoreTarget(null)
    loadSnapshots()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [driverID, name, shown, state])

  const handleCreateSnapshot = async () => {
    const label = snapDraft.trim()
    if (!label) return
    setSnapBusy('create')
    try {
      await api.CreateSnapshot(driverID, name, label)
      setSnapDraft('')
      setCreatingSnap(false)
      onToast(tr('toastSnapshotCreated', { name: label }))
      loadSnapshots()
    } catch (e) {
      onError(tr('failSnapshot'), e)
    } finally {
      setSnapBusy('')
    }
  }
  const handleRestoreSnapshot = async (snapName: string) => {
    setRestoreTarget(null)
    setSnapBusy(`restore:${snapName}`)
    try {
      await api.RestoreSnapshot(driverID, name, snapName)
      onToast(tr('toastSnapshotRestored', { name: snapName }))
      loadSnapshots()
    } catch (e) {
      onError(tr('failSnapshot'), e)
    } finally {
      setSnapBusy('')
    }
  }
  const handleDeleteSnapshot = async (snapName: string) => {
    setSnapBusy(`delete:${snapName}`)
    try {
      await api.DeleteSnapshot(driverID, name, snapName)
      onToast(tr('toastSnapshotDeleted', { name: snapName }))
      loadSnapshots()
    } catch (e) {
      onError(tr('failSnapshot'), e)
    } finally {
      setSnapBusy('')
    }
  }

  if (!shown) return null
  return (
    <>
      <section className="section">
        <div className="section-title">
          <span className="hstack">
            <HostIcon name="snapshot"><History size={14} aria-hidden="true" /></HostIcon>
            <span>{tr('snapshotsTitle')}</span>
            <span className="snap-meta-hint">· {tr('snapshotHint')}</span>
          </span>
          <Tip label={locked ? tr('snapshotStopFirst') : tr('snapshotCreate')}>
            <span>
              <Button
                variant="ghost"
                icon={<Plus size={13} aria-hidden="true" />}
                disabled={locked || !!snapBusy}
                onClick={() => setCreatingSnap((v) => !v)}
              >
                {tr('snapshotCreate')}
              </Button>
            </span>
          </Tip>
        </div>
        <div className="conn-list">
          {creatingSnap && (
            <div className="snap-create-bar">
              <input
                className="input rg-p-input"
                value={snapDraft}
                maxLength={64}
                spellCheck={false}
                autoComplete="off"
                placeholder={tr('snapshotNamePlaceholder')}
                autoFocus
                onChange={(e) => setSnapDraft(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === 'Enter' && snapDraft.trim()) { e.preventDefault(); void handleCreateSnapshot() }
                  if (e.key === 'Escape') { e.preventDefault(); setCreatingSnap(false) }
                }}
              />
              <Button variant="primary" busy={snapBusy === 'create'} disabled={!snapDraft.trim() || !!snapBusy} onClick={() => void handleCreateSnapshot()}>
                {tr('save')}
              </Button>
              <Button variant="ghost" onClick={() => setCreatingSnap(false)}>{tr('cancel')}</Button>
            </div>
          )}
          {snapshots.length === 0 ? (
            <div className="conn-row">
              <span className="conn-meta">{tr('snapshotEmpty')}</span>
            </div>
          ) : (
            snapshots.map((s) => (
              <div className="conn-row" key={s.id || s.name}>
                <div className="conn-main">
                  <span className="conn-title">{s.name}</span>
                  {s.created_at > 0 && <span className="conn-meta tnum">{formatShortTime(s.created_at * 1000, locale)}</span>}
                </div>
                <div className="conn-ctrl">
                  <Button
                    icon={<RotateCcw size={13} aria-hidden="true" />}
                    busy={snapBusy === `restore:${s.name}`}
                    disabled={locked || !!snapBusy}
                    onClick={() => setRestoreTarget(s.name)}
                  >
                    {tr('snapshotRestore')}
                  </Button>
                  <IconButton
                    small
                    label={tr('snapshotDelete')}
                    icon={<Trash size={14} />}
                    busy={snapBusy === `delete:${s.name}`}
                    disabled={locked || !!snapBusy}
                    onClick={() => void handleDeleteSnapshot(s.name)}
                  />
                </div>
              </div>
            ))
          )}
        </div>
      </section>

      {restoreTarget && (
        <Alert.Root open onOpenChange={(open) => { if (!open) setRestoreTarget(null) }}>
          <Alert.Portal>
            <Alert.Overlay className="overlay" />
            <Alert.Content className="dialog rg-p-dialog sm" data-tone="danger">
              <div className="dialog-body">
                <Alert.Title className="dialog-title">{tr('snapshotRestoreTitle', { name: restoreTarget })}</Alert.Title>
                <Alert.Description className="dialog-desc">{tr('snapshotRestoreDesc')}</Alert.Description>
              </div>
              <div className="dialog-foot">
                <Alert.Cancel asChild><button type="button" className="btn rg-p-button">{tr('cancel')}</button></Alert.Cancel>
                <Alert.Action asChild>
                  <button type="button" className="btn rg-p-button btn-danger" onClick={() => void handleRestoreSnapshot(restoreTarget)}>
                    {tr('snapshotRestore')}
                  </button>
                </Alert.Action>
              </div>
            </Alert.Content>
          </Alert.Portal>
        </Alert.Root>
      )}
    </>
  )
}
