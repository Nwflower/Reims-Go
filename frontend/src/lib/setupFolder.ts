import { DataRootCheck } from '../types'

type DataRootSelectionSource = 'preset' | 'custom'

export interface DataRootSelection {
  path: string
  source: DataRootSelectionSource
  immediate: boolean
  seq?: number
}

export interface DataRootCheckState {
  path: string
  result: DataRootCheck
  source: DataRootSelectionSource
}

export const DATA_ROOT_CHECK_DEBOUNCE_MS = 180

/**
 * Updates the active data-root selection. Immediate triggers (preset click,
 * Browse pick, input focus) always advance `seq` so they cancel any pending
 * debounce or retry a failed check for the same path.
 */
export function nextDataRootSelection(
  prev: DataRootSelection,
  path: string,
  source: DataRootSelectionSource,
  immediate: boolean,
): DataRootSelection {
  if (!immediate && prev.path === path && prev.source === source) return prev
  return { path, source, immediate, seq: (prev.seq ?? 0) + 1 }
}

/**
 * Returns the check result that should stay visible for the active selection.
 * Keeping the previous custom result only while typing avoids unmounting and
 * remounting feedback lines on every keystroke without leaking stale feedback
 * across preset switches or Browse picks.
 */
export function resolveVisibleDataRootCheck(
  selection: DataRootSelection,
  check: DataRootCheckState | null,
): DataRootCheck | null {
  if (!selection.path || !check) return null
  if (check.source !== selection.source) return null
  if (check.path === selection.path) return check.result
  if (!selection.immediate && selection.source === 'custom') return check.result
  return null
}

/**
 * Continue is enabled only after a successful check for the exact current path
 * and source, so users always see warnings or errors before submitting.
 */
export function canSubmitDataRoot(
  selection: DataRootSelection,
  check: DataRootCheckState | null,
): boolean {
  return !!selection.path
    && !!check
    && check.source === selection.source
    && check.path === selection.path
    && !check.result.error
}

export function shouldShowCustomFreeHint(
  selection: DataRootSelection,
  visibleCheck: DataRootCheck | null,
): visibleCheck is DataRootCheck {
  return selection.source === 'custom' && !!selection.path && !!visibleCheck && !visibleCheck.error
}
