import React from 'react'
import { t } from '../i18n'
import type { ParsedAppError } from '../i18n'
import type { Locale } from '../types'

export function NetworkErrorNotice({ error, locale }: { error: ParsedAppError | null; locale: Locale }) {
  if (!error?.summary) return null
  return <div className="notice notice-error" role="alert">
    <div>{error.summary}{error.code && <> <span className="selectable">[{error.code}]</span></>}</div>
    {error.rawDetail && <details className="network-error-details">
      <summary>{t(locale, 'errRawDetailsToggle')}</summary>
      <pre className="selectable">{error.rawDetail}</pre>
    </details>}
  </div>
}
