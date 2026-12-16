import type { AppUpdateInfo, Task } from '../types'
import type { UpdateMode } from './hostCapabilities'
import { REPO_URL } from './titleMenu'

export type UpdatePhase = 'none' | 'manual' | 'available' | 'downloading' | 'ready' | 'failed'

// Old backends may still return a Windows download for a manual update.
export function visibleRelease(mode: UpdateMode, info: AppUpdateInfo | null): AppUpdateInfo | null {
  if (!info || mode === 'unavailable') return null
  if (mode === 'automatic') return info
  const releases = REPO_URL + '/releases'
  const tag = info.page_url?.startsWith(releases + '/tag/') ? info.page_url.slice(releases.length + 5) : ''
  const page = /^[a-zA-Z0-9][a-zA-Z0-9.-]*$/.test(tag) ? releases + '/tag/' + tag : releases
  const name = info.asset_name ?? ''
  const match = /^reims-go-([a-z0-9.-]+)-(darwin|macos)-arm64\.(zip|dmg)$/i.exec(name)
  const asset = page !== releases && match && match[1].toLowerCase() === info.latest?.toLowerCase()
    && info.download_url === releases + '/download/' + tag + '/' + name
  return { ...info, page_url: page, download_url: asset ? info.download_url : undefined }
}

export function updatePhase(mode: UpdateMode, info: AppUpdateInfo | null, task: Task | null): UpdatePhase {
  if (mode === 'unavailable' || !info?.has_update) return 'none'
  if (mode === 'manual') return 'manual'
  if (task?.status === 'running') return 'downloading'
  if (task?.status === 'done') return 'ready'
  return task?.status === 'failed' ? 'failed' : 'available'
}
