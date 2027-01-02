function refreshWave<T>(detail: boolean) {
  let resolve!: (value: T | null) => void
  let reject!: (reason: unknown) => void
  const promise = new Promise<T | null>((ok, fail) => { resolve = ok; reject = fail })
  return { detail, promise, resolve, reject }
}

/** Polls share the current read. Mutations and events arriving during it share
 * one subsequent read, whose completion cannot be delayed by later arrivals.
 * Every live read can publish data. Only the latest can change navigation.
 */
export function coalesceRefresh<T>(run: (
  detail: boolean, cancelled: () => boolean, whenLatest: (commit: () => void) => void,
) => Promise<T>) {
  type Wave = ReturnType<typeof refreshWave<T>>
  let active: Wave | undefined
  let queued: Wave | undefined
  let stopped = false

  async function execute(wave: Wave) {
    const cancelled = () => active !== wave
    const whenLatest = (commit: () => void) => {
      if (!cancelled() && !queued) commit()
    }
    try {
      wave.resolve(await run(wave.detail, cancelled, whenLatest))
    } catch (error) {
      wave.reject(error)
    } finally {
      if (!cancelled()) {
        active = queued
        queued = undefined
        if (active) void execute(active)
      }
    }
  }

  function refresh(reloadDetail = false) {
    if (stopped) return Promise.resolve(null)
    if (active) {
      queued ??= refreshWave<T>(reloadDetail)
      queued.detail ||= reloadDetail
      return queued.promise
    }
    const wave = refreshWave<T>(reloadDetail)
    active = wave
    void execute(wave)
    return wave.promise
  }
  return Object.assign(refresh, {
    start() {
      stopped = false
      return refresh()
    },
    poll() { return active?.promise ?? refresh() },
    cancel() {
      stopped = true
      active?.resolve(null)
      queued?.resolve(null)
      active = queued = undefined
    },
  })
}

export function stateChanged(
  payload: true | { scope?: unknown } | null | undefined,
  refresh: (detail: boolean) => Promise<unknown>,
  refreshStats: () => void,
  bumpThemeRevision: () => void,
) {
  const scope = payload === true || payload == null ? 'all' : payload.scope
  const narrow = scope === 'host' || scope === 'session'
  void refresh(!narrow)
  if (narrow) return
  if (scope !== 'plugins' && scope !== 'runtime') refreshStats()
  if (scope !== 'vm') bumpThemeRevision()
}
