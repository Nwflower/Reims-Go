import type { AppState } from '../types'
import { isAppleSilicon } from './guestDrivers'

/** Counts actionable host health recommendations shown in HostView and the sidebar badge. */
export function countHostAdvice(state: AppState | null | undefined, hostReady: boolean): number {
  if (!state) return 0
  const { host } = state
  const nativeHost = isAppleSilicon(host)
  let count = 0
  if (!hostReady) count += 1
  if (!nativeHost && host.os === 'windows') {
    if (host.processor_scheduling && host.processor_scheduling !== 'background') count += 1
    if (host.defender_realtime_active) count += 1
  }
  return count
}
