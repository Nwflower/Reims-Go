import { useCallback, useLayoutEffect, useRef, useState } from 'react'
import type { Dispatch, RefObject, SetStateAction } from 'react'
import { OVERVIEW_ID, PAGE_IDS } from '../components/Sidebar'
import { parseAppError } from '../i18n'
import type { AppState } from '../types'
import { api } from '../wails'
import { vmRefKey } from './vmRef'

type FolderResult = (snapshot: AppState | null, error?: unknown) => void

export function useAppStateRefresh(
  setSelectedPage: Dispatch<SetStateAction<string>>,
  creatingNames: RefObject<Set<string>>,
  setupDismissed: RefObject<boolean>,
) {
  const [state, setState] = useState<AppState | null>(null)
  const [loadError, setLoadError] = useState('')
  const [detailRevision, setDetailRevision] = useState(0)
  const generation = useRef(0)
  const detailRefreshPending = useRef(false)
  const folderResult = useRef<FolderResult | null>(null)
  const invalidateDetail = useCallback(() => setDetailRevision((revision) => revision + 1), [])

  useLayoutEffect(() => () => { ++generation.current }, [])
  const refresh = useCallback(async (reloadDetail = false) => {
    const requested = ++generation.current
    detailRefreshPending.current ||= reloadDetail
    let snapshot: AppState
    try {
      snapshot = await api.GetState()
    } catch (error) {
      if (requested !== generation.current) return
      setLoadError(parseAppError(error).summary)
      const completeFolder = folderResult.current
      folderResult.current = null
      completeFolder?.(null, error)
      return
    }
    if (requested !== generation.current) return
    if (snapshot.needs_setup) setupDismissed.current = false
    setState(snapshot)
    setLoadError('')
    setSelectedPage((current) => {
      if (PAGE_IDS.includes(current) || (snapshot.vms ?? []).some((vm) => vmRefKey(vm) === current || vm.name === current)) return current
      return creatingNames.current.has(current) ? current : OVERVIEW_ID
    })
    if (detailRefreshPending.current) {
      detailRefreshPending.current = false
      invalidateDetail()
    }
    const completeFolder = folderResult.current
    folderResult.current = null
    completeFolder?.(snapshot)
  }, [creatingNames, invalidateDetail, setSelectedPage, setupDismissed])

  const refreshAfterFolderSetup = (completeFolder: FolderResult) => {
    folderResult.current = completeFolder
    return refresh()
  }

  return { state, setState, loadError, refresh, detailRevision, invalidateDetail, refreshAfterFolderSetup }
}
