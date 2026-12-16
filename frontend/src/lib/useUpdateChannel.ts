import { useRef, type Dispatch, type SetStateAction } from 'react'
import type { AppState } from '../types'
import { api } from '../wails'

export function useUpdateChannel(
  state: AppState | null,
  setState: Dispatch<SetStateAction<AppState | null>>,
  refresh: () => Promise<unknown>,
  recheck: (requested: string) => Promise<void>,
) {
  const appChannelSeqRef = useRef(0)
  const appChannelPendingRef = useRef<'stable' | 'alpha' | 'dev' | null>(null)
  const appChannelFlushRef = useRef<Promise<void> | null>(null)
  const appUpdateChannel = state?.config.app_update_channel === 'alpha' || state?.config.app_update_channel === 'dev' ? state.config.app_update_channel : 'stable'
  const setAppUpdateChannel = async (ch: 'stable' | 'alpha' | 'dev') => {
    const seq = ++appChannelSeqRef.current
    setState((prev) => (prev ? { ...prev, config: { ...prev.config, app_update_channel: ch } } : prev))
    appChannelPendingRef.current = ch
    if (!appChannelFlushRef.current) {
      appChannelFlushRef.current = (async () => {
        while (appChannelPendingRef.current !== null) {
          const target = appChannelPendingRef.current
          appChannelPendingRef.current = null
          await api.SetAppUpdateChannel(target)
        }
      })().finally(() => { appChannelFlushRef.current = null })
    }
    try { await appChannelFlushRef.current } catch (e) {
      if (appChannelSeqRef.current === seq) { appChannelPendingRef.current = null; void refresh(); throw e }
      return
    }
    if (appChannelSeqRef.current !== seq) return
    await recheck(ch)
    if (appChannelSeqRef.current === seq) void refresh()
  }
  return { appUpdateChannel, setAppUpdateChannel } as const
}
