import React from 'react'
import { I18nKey, t } from '../../i18n'
import { DiskCache, Locale } from '../../types'
import { Segmented, SetRow } from '../../ui/settings'

interface Props {
  locale: Locale
  value: DiskCache
  dirty: boolean
  supported?: boolean
  reason?: string
  onReset: () => void
  resetLabel: string
  error?: string
  onChange: (cache: DiskCache) => void
}

export const DiskCacheRow: React.FC<Props> = ({ locale, value, dirty, supported = true, reason, onReset, resetLabel, error, onChange }) => {
  const tr = (k: I18nKey, v?: Record<string, string | number>) => t(locale, k, v)
  const baseDesc = value === 'writeback'
    ? tr('diskCacheDescWriteback')
    : value === 'none'
      ? tr('diskCacheDescNone')
      : value === 'unsafe'
        ? tr('diskCacheDescUnsafe')
        : tr('diskCacheDescDefault')
  const rowDisabled = !supported && value === 'default'
  const disableNonDefault = !supported
  const desc = !supported && value !== 'default' && reason
    ? `${baseDesc} · ${reason}`
    : baseDesc

  return (
    <SetRow
      field="disk_cache"
      dirty={dirty}
      disabled={rowDisabled}
      reason={reason}
      onReset={onReset}
      resetLabel={resetLabel}
      error={error}
      title={tr('diskCacheTitle')}
      desc={desc}
      control={
        <Segmented
          label={tr('diskCacheTitle')}
          value={value}
          onChange={onChange}
          options={[
            { value: 'default', label: tr('diskCacheOptionDefault') },
            { value: 'writeback', label: tr('diskCacheOptionWriteback'), disabled: disableNonDefault },
            { value: 'none', label: tr('diskCacheOptionNone'), disabled: disableNonDefault },
            { value: 'unsafe', label: tr('diskCacheOptionUnsafe'), disabled: disableNonDefault },
          ]}
        />
      }
    />
  )
}
