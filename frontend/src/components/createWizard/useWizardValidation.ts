import { useEffect, useState } from 'react'
import { parseAppError } from '../../i18n'
import type { CreateOpts, ValidationIssue } from '../../types'
import { api } from '../../wails'
import { buildCreatePayload } from './wizardDefaults'

/** Keep validating edits after the first review, including changes back on the source step. */
export function useWizardValidation(
  enabled: boolean,
  step: 1 | 2,
  effectiveOpts: CreateOpts,
  captureSupported: boolean,
  setErr: (message: string) => void,
) {
  const [checking, setChecking] = useState(false)
  const [issues, setIssues] = useState<ValidationIssue[]>([])
  const [cmdPreview, setCmdPreview] = useState('')
  const [validationRefresh, setValidationRefresh] = useState(0)

  useEffect(() => {
    if (!enabled || issues.length === 0) return
    const onFocus = () => setValidationRefresh((n) => n + 1)
    window.addEventListener('focus', onFocus)
    return () => window.removeEventListener('focus', onFocus)
  }, [enabled, issues.length])

  useEffect(() => {
    if (!enabled) return
    let live = true
    setChecking(true)
    const timer = setTimeout(() => {
      const payload = buildCreatePayload(effectiveOpts, captureSupported)
      Promise.all([api.ValidateCreate(payload), api.PreviewCreate(payload)])
        .then(([iss, cmd]) => {
          if (!live) return
          setIssues(iss ?? [])
          setCmdPreview(cmd)
          setErr('')
        })
        .catch((e) => {
          if (!live) return
          setCmdPreview('')
          setErr(parseAppError(e).summary)
        })
        .finally(() => { if (live) setChecking(false) })
    }, 200)
    return () => { live = false; clearTimeout(timer) }
  }, [enabled, step, effectiveOpts, validationRefresh, captureSupported, setErr])

  return { checking, issues, cmdPreview }
}
