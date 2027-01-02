import { useEffect, useRef, useState } from 'react'
import { parseAppError } from '../../i18n'

type Endpoint<M> = { mode: M; url: string }
type Feedback<R> =
  | { kind: 'invalid' | 'saved' }
  | { kind: 'success'; result: R }
  | { kind: 'failure'; reason: string }

interface EndpointConfig<M, R> {
  initial: Endpoint<M>
  load: () => Promise<Endpoint<M> | null>
  save: (value: Endpoint<M>) => Promise<void>
  test: (value: Endpoint<M>) => Promise<R>
  normalize: (url: string) => string
  valid: (url: string) => boolean
  isPreset: (url: string) => boolean
  customValue: string
  keepCustom?: boolean
  onRefresh: () => void
  onError: (error: unknown) => void
}

// Each data root mounts its own editor. A late read or test must never replace a newer edit.
export function useEndpointConfig<M, R>(config: EndpointConfig<M, R>) {
  const { initial, load, normalize, valid, isPreset, customValue, keepCustom } = config
  const [saved, setSaved] = useState(initial)
  const [custom, setCustom] = useState(() => !isPreset(initial.url))
  const [draft, setDraft] = useState(initial.url)
  const [saving, setSaving] = useState(false)
  const [testing, setTesting] = useState(false)
  const [feedback, setFeedback] = useState<Feedback<R> | null>(null)
  const revision = useRef(0)
  const savedRevision = useRef(0)
  const pendingSaves = useRef(0)

  function sync(value: Endpoint<M>, custom = !isPreset(value.url)) {
    setSaved(value)
    setCustom(custom)
    setDraft(value.url)
  }

  useEffect(() => {
    const seq = ++revision.current
    load().then((value) => {
      if (value && seq === revision.current) sync(value)
    }).catch((e) => console.warn('[settings] endpoint load failed:', e))
    return () => { savedRevision.current = ++revision.current }
  }, [load])

  function edit() {
    setFeedback(null)
    setTesting(false)
    return ++revision.current
  }

  async function save(value: Endpoint<M>, nextCustom?: boolean) {
    if (saving) return
    const seq = edit()
    pendingSaves.current++
    setSaving(true)
    try {
      await config.save(value)
      if (seq < savedRevision.current) return
      savedRevision.current = seq
      if (seq === revision.current) {
        sync(value, nextCustom)
        setFeedback({ kind: 'saved' })
      } else {
        // Preserve the draft. The next blur must compare it against this successful write.
        setSaved(value)
      }
      config.onRefresh()
    } catch (e) {
      if (seq === revision.current) config.onError(e)
    } finally {
      // Draft edits invalidate the result, but only settled writes release the save lock.
      pendingSaves.current--
      setSaving(pendingSaves.current > 0)
    }
  }

  function changeMode(mode: M) {
    if (mode !== saved.mode) void save({ ...saved, mode }, keepCustom ? custom : undefined)
  }

  function select(value: string) {
    if (saving) return
    if (value === customValue || value === saved.url) {
      edit()
      sync(saved, value === customValue)
    } else {
      void save({ ...saved, url: value }, false)
    }
  }

  function target() {
    const raw = custom ? draft.trim() : saved.url
    if (valid(raw)) return { mode: saved.mode, url: normalize(raw) }
    edit()
    setFeedback({ kind: 'invalid' })
  }

  function commit(force: boolean) {
    if (saving) return
    const value = target()
    if (value && (force || value.url !== saved.url)) void save(value, keepCustom || undefined)
  }

  async function test() {
    if (testing || saving) return
    const value = target()
    if (!value) return
    const seq = edit()
    setTesting(true)
    try {
      const result = await config.test(value)
      if (seq === revision.current) setFeedback({ kind: 'success', result })
    } catch (e) {
      if (seq === revision.current) setFeedback({ kind: 'failure', reason: parseAppError(e).summary || String(e) })
    } finally {
      if (seq === revision.current) setTesting(false)
    }
  }

  return {
    mode: saved.mode, changeMode, saving, testing, feedback, test, commit, custom, draft,
    value: custom ? customValue : saved.url,
    select,
    changeDraft(value: string) {
      edit()
      setDraft(value)
    },
  }
}
