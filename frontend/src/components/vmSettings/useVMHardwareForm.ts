import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import {
  buildSettingsSaveDiff, copyField, countChangedSettingsFields, expandTouchedSettingsFields,
  normalizeResolution, reconcileSettingsFormOnBaseChange,
} from '../../lib/displayResolution'
import { parseMemoryGB } from '../../lib/format'
import type { SetOpts, ValidationIssue } from '../../types'
import { api } from '../../wails'

type Field = Exclude<keyof SetOpts, 'name' | 'env'>
type SaveResult =
  | { kind: 'invalid'; issues: ValidationIssue[] }
  | { kind: 'error'; error: unknown }
  | { kind: 'saved'; stale: boolean }

export const DISPLAY_COUNTS = [1, 2, 3, 4].map((value) => ({ value, label: String(value) }))

export const normPath = (s: string | undefined) => (s ?? '').replace(/\//g, '\\').toLowerCase()

function same(field: Field, a: SetOpts[Field], b: SetOpts[Field]): boolean {
  switch (field) {
    case 'memory': return parseMemoryGB(a as string) === parseMemoryGB(b as string)
    case 'gpu': return normPath(a as string) === normPath(b as string)
    case 'resolution': return normalizeResolution(a as string) === normalizeResolution(b as string)
    case 'log_level':
    case 'extra_args':
    case 'audio_backend':
    case 'disk_cache':
    case 'guest_lang': return String(a ?? '').trim() === String(b ?? '').trim()
    default: return a === b
  }
}

const quickFields: Field[] = ['cpus', 'memory', 'resolution', 'displays']

// The inspector stages manual resolutions only. The full editor also tracks auto
// mode and retains touched fields (including partial edits) through host refreshes.
export function useVMHardwareForm(vmKey: string, base: SetOpts, fields: Field[] | 'inspector') {
  const quick = fields === 'inspector'
  const [form, setForm] = useState(base)
  const [issues, setIssues] = useState<ValidationIssue[]>([])
  const [busy, setBusy] = useState(false)
  const touchedFieldsRef = useRef(new Set<Field>())
  const previous = useRef({ vmKey, base })
  const session = useRef(0)
  useLayoutEffect(() => () => { ++session.current }, [vmKey])

  useEffect(() => {
    // Ignore the placeholder while the inspector waits for matching VM detail.
    if (!base.name) return
    const prev = previous.current
    previous.current = { vmKey, base }
    if (prev.vmKey !== vmKey) {
      touchedFieldsRef.current.clear()
      setIssues([])
      setBusy(false)
    }
    const touched = new Set(touchedFieldsRef.current)
    setForm((cur) => {
      const touchedFields = quick
        ? new Set(quickFields.filter((f) => !same(f, cur[f], prev.base[f])))
        : touched
      const next = reconcileSettingsFormOnBaseChange({
        previousVMKey: prev.vmKey, nextVMKey: vmKey, form: cur, base, touchedFields,
      }).form
      if (base.capture === undefined && next.capture !== undefined) return { ...next, capture: undefined }
      if (base.capture !== undefined && next.capture === undefined) return { ...next, capture: base.capture }
      return next
    })
  }, [vmKey, base, quick])

  const dirty = (f: Field) => !(f === 'capture' && base.capture === undefined) && !same(f, form[f], base[f])
  const changed = (quick ? quickFields : fields).filter(dirty)
  const changedCount = countChangedSettingsFields(changed)

  function set(patch: Partial<SetOpts>) {
    const touched = expandTouchedSettingsFields(Object.keys(patch)) as Field[]
    for (const f of touched) touchedFieldsRef.current.add(f)
    setForm((cur) => ({ ...cur, ...patch }))
    setIssues((list) => list.filter((i) => !touched.includes(i.field as Field)))
  }

  function resetField(field: Field) {
    const clear = expandTouchedSettingsFields([field]) as Field[]
    for (const f of clear) touchedFieldsRef.current.delete(f)
    setForm((cur) => {
      const next = { ...cur }
      for (const f of clear) copyField(next, base, f)
      return next
    })
    setIssues((list) => list.filter((i) => !clear.includes(i.field as Field)))
  }

  function resetForm() {
    touchedFieldsRef.current.clear()
    setForm(base)
    setIssues([])
  }

  async function submit(): Promise<SaveResult | undefined> {
    if (busy || !changedCount || form.name !== base.name) return
    const generation = session.current
    setIssues([])
    setBusy(true)
    try {
      const diff = buildSettingsSaveDiff(base.name, changed, form, base)
      if (quick && changed.includes('resolution')) diff.auto_resolution = false
      const errors = await api.ValidateSet(diff)
      if (generation !== session.current) return
      if (errors?.length) {
        setIssues(errors)
        return { kind: 'invalid', issues: errors }
      }
      await api.ApplyVMSettings(diff)
      return { kind: 'saved', stale: generation !== session.current }
    } catch (error) {
      if (generation === session.current) return { kind: 'error', error }
    } finally {
      if (generation === session.current) setBusy(false)
    }
  }

  return { form, set, dirty, changed, changedCount, touchedFieldsRef, issues, busy, setBusy, submit, resetField, resetForm }
}
