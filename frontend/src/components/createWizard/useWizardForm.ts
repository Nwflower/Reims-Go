import { useCallback, useRef, useState } from 'react'
import type { CreateOpts } from '../../types'
import { defaultCreateOpts } from './wizardDefaults'

/** Only user edits mark fields as touched. Late recommendations must respect them. */
export function useWizardForm(params: Parameters<typeof defaultCreateOpts>[0]) {
  const [opts, setOpts] = useState(() => defaultCreateOpts(params))
  const [err, setErr] = useState('')
  const touched = useRef(new Set<keyof CreateOpts>(params.draft?.opts ? [
    'name', 'cpus', 'memory', 'disk_size', 'graphics', 'resolution', 'auto_resolution', 'network_mode', 'network', 'guest_lang',
  ] : []))
  const patch = useCallback((changes: Partial<CreateOpts>) => {
    for (const key of Object.keys(changes) as (keyof CreateOpts)[]) touched.current.add(key)
    setOpts((current) => ({ ...current, ...changes }))
  }, [])

  return { opts, setOpts, touched, patch, err, setErr }
}

export type WizardForm = ReturnType<typeof useWizardForm>
