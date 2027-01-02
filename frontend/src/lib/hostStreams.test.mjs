import assert from 'node:assert/strict'
import { loadTestModule } from '../../scripts/load-test-module.mjs'

// Vitest --globals and the repository's dependency-free node --test runner.
const test = globalThis.test ?? (await import('node:test')).test
const { mergeTasks, summarizeTasks, upsertTask, coalesceRefresh, stateChanged, LogBuffer } = await loadTestModule(`
  export * from './lib/tasks'
  export * from './lib/stateRefresh'
  export * from './lib/logs'
`)

test('1000 snapshot tasks share one copy and preserve terminal events and ordering', () => {
  let copies = 0
  const finished = { id: '0', updated_at: 100, status: 'done' }
  const prev = new Proxy({ 0: finished }, { ownKeys(target) { copies++; return Reflect.ownKeys(target) } })
  const tasks = Array.from({ length: 1000 }, (_, i) => ({
    id: String(i), updated_at: i, status: 'running', kind: 'runtime-install',
    installer_phase: i === 999 ? 'queued' : 'downloading',
  }))
  const next = mergeTasks(prev, tasks)
  assert.equal(copies, 1)
  assert.equal(Object.keys(next).length, 1000)
  assert.equal(next['0'], finished)
  assert.equal(next['301'], tasks[301])
  assert.equal(prev['301'], undefined)
  const result = summarizeTasks(next)
  assert.equal(result.task, tasks[998])
  assert.equal(result.runtimeTask, tasks[999])
  assert.equal(result.running, 999)
  const duplicates = [{ ...tasks[1], status: 'done' }, tasks[1], tasks[0]]
  assert.equal(mergeTasks(next, duplicates)['1'].status, 'done')
  assert.equal(mergeTasks(prev, [tasks[0]]), prev)
})

test('timestamps win first, then terminal status, then arrival order', () => {
  for (const [before, after, older, tied, newer] of [
    ['running', 'running', false, true, true],
    ['running', 'done', false, true, true],
    ['done', 'running', false, false, true],
    ['failed', 'canceled', false, true, true],
  ]) {
    const current = { id: 'x', updated_at: 10, status: before }
    for (const [time, replace] of [[9, older], [10, tied], [11, newer]]) {
      const incoming = { id: 'x', updated_at: time, status: after }
      const expected = replace ? incoming : current
      assert.equal(upsertTask({ x: current }, incoming).x, expected)
      assert.equal(mergeTasks({ x: current }, [incoming]).x, expected)
      assert.equal(mergeTasks({}, [current, incoming]).x, expected)
    }
  }
})

test('shared summary keeps the newest app update per release and the active VM creations', () => {
  const progress = { id: 'a', status: 'running', kind: 'app-update', subject: '1.0', updated_at: 1 }
  const done = { ...progress, id: 'b', status: 'done', updated_at: 20 }
  const create = { ...progress, id: 'c', kind: 'vm-create', subject: 'mac', installer_phase: 'queued' }
  const other = { ...done, id: 'd', subject: '2.0' }
  const summary = summarizeTasks({ done, create, other, progress })
  assert.equal(summary.updates.get('1.0'), done)
  assert.equal(summary.updates.get('2.0'), other)
  assert.deepEqual(summary.creates, [create])
  assert.equal(summary.downloading, true)
  assert.equal(summary.task, progress)
})

test('VM changes refresh stats without rebuilding plugin UI, host and session skip both', () => {
  function dispatch(payload) {
    const calls = []
    stateChanged(payload, async (detail) => calls.push(detail), () => calls.push('stats'), () => calls.push('theme'))
    return calls
  }
  assert.deepEqual(dispatch({ scope: 'vm' }), [true, 'stats'])
  for (const scope of ['session', 'host']) assert.deepEqual(dispatch({ scope }), [false])
  for (const scope of ['plugins', 'runtime']) assert.deepEqual(dispatch({ scope }), [true, 'theme'])
  for (const event of [true, null, undefined, {}, { scope: undefined }, { scope: null }, { scope: '' },
    { scope: 7 }, { scope: false }, { scope: {} }, { scope: 'all' }, { scope: 'future' }]) {
    assert.deepEqual(dispatch(event), [true, 'stats', 'theme'])
  }
})

test('bursts during a read share one trailing refresh and keep detail intent', async () => {
  const calls = []
  const first = Promise.withResolvers()
  const refresh = coalesceRefresh(async (detail, cancelled) => {
    calls.push(detail)
    if (calls.length === 1) {
      await first.promise
      assert.equal(cancelled(), false)
    }
    return calls.length
  })
  const result = refresh()
  const next = refresh()
  assert.notEqual(next, result)
  for (let i = 0; i < 100; i++) assert.equal(refresh(i === 50), next)
  assert.deepEqual(calls, [false])
  first.resolve()
  assert.equal(await result, 1)
  assert.equal(await next, 2)
  assert.deepEqual(calls, [false, true])
  assert.equal(await refresh(), 3)
})

test('slow reads still commit while polls arrive and a detail refresh waits', async () => {
  const commits = []
  const first = Promise.withResolvers(), second = Promise.withResolvers()
  const refresh = coalesceRefresh(async (detail, cancelled) => {
    const value = await (detail ? second : first).promise
    if (!cancelled()) commits.push(value)
    return value
  })
  const done = refresh.start()
  for (let i = 0; i < 10; i++) refresh.poll()
  const detail = refresh(true)
  first.resolve(1)
  assert.equal(await done, 1)
  assert.deepEqual(commits, [1])
  for (let i = 0; i < 10; i++) assert.equal(refresh.poll(), detail)
  second.resolve(2)
  assert.equal(await detail, 2)
  assert.deepEqual(commits, [1, 2])
})

test('a continuous event stream releases each action as soon as its own read finishes', async () => {
  const reads = [], completed = []
  const refresh = coalesceRefresh(async () => {
    const request = Promise.withResolvers()
    reads.push(request)
    return request.promise
  })
  let current = refresh()
  for (let i = 0; i < 8; i++) {
    current.then((value) => completed.push(value))
    const next = refresh()
    assert.equal(refresh(true), next)
    assert.equal(reads.length, i + 1)
    reads[i].resolve(i)
    await new Promise(setImmediate)
    // The next read has already started and remains deliberately unresolved.
    assert.equal(reads.length, i + 2)
    assert.deepEqual(completed, Array.from({ length: i + 1 }, (_, n) => n))
    current = next
  }
  reads[8].resolve(8)
  assert.equal(await current, 8)
})

test('a superseded VM list cannot revert selection after cloning, a current deletion still can', async () => {
  const reads = [], reconciled = []
  let selected = 'driver:source'
  const refresh = coalesceRefresh(async (_, cancelled, whenLatest) => {
    const request = Promise.withResolvers()
    reads.push(request)
    const keys = await request.promise
    if (cancelled()) return null
    whenLatest(() => {
      reconciled.push(keys)
      if (!keys.includes(selected)) selected = '__overview__'
    })
    return keys
  })
  const poll = refresh.poll()
  selected = 'driver:clone'
  const cloned = refresh(true)
  reads[0].resolve(['driver:source'])
  await poll
  assert.deepEqual(reconciled, [])
  assert.equal(selected, 'driver:clone')
  reads[1].resolve(['driver:source', 'driver:clone'])
  await cloned
  assert.equal(selected, 'driver:clone')
  const deleted = refresh(true)
  reads[2].resolve(['driver:source'])
  await deleted
  assert.equal(selected, '__overview__')
  assert.equal(reconciled.length, 2)
})

test('unmount cancels pending work and a late response cannot affect a remount', async () => {
  const reads = [], commits = []
  const refresh = coalesceRefresh(async (detail, cancelled) => {
    const request = Promise.withResolvers()
    reads.push(request)
    const result = await request.promise
    if (!cancelled()) commits.push(result)
    return result
  })
  const previous = refresh.start()
  const pending = refresh(true)
  refresh.cancel()
  assert.equal(await pending, null)
  assert.equal(await previous, null)
  assert.equal(await refresh(), null)
  const current = refresh.start()
  reads[0].resolve(1)
  await new Promise(setImmediate)
  assert.equal(refresh.poll(), current)
  assert.equal(reads.length, 2)
  reads[1].resolve(2)
  assert.equal(await current, 2)
  assert.deepEqual(commits, [2])
})

test('a failed read rejects only its own callers and releases the slot', async () => {
  let attempts = 0
  const refresh = coalesceRefresh(async () => {
    attempts++
    if (attempts % 2) throw Error('offline')
    return attempts
  })
  const first = refresh()
  const next = refresh()
  await assert.rejects(first, /offline/)
  assert.equal(await next, 2)
  await assert.rejects(refresh(), /offline/)
  assert.equal(await refresh(), 4)
})

test('closed log buffer batches errors only, reopening and wrapping preserve the last 2000 lines', () => {
  let tick
  globalThis.window = {
    setTimeout(fn, ms) { assert.equal(tick, undefined); assert.equal(ms, 75); tick = fn; return 1 },
    clearTimeout() { tick = undefined },
  }
  function flush() { const fn = tick; tick = undefined; fn() }
  try {
    const snapshots = [], errors = []
    const buffer = new LogBuffer((lines) => snapshots.push(lines), (n) => errors.push(n))
    for (let i = 0; i < 3000; i++) buffer.push({ line: String(i) })
    assert.equal(tick, undefined)
    buffer.push({ line: 'error' })
    buffer.push({ line: 'failed' })
    flush()
    assert.deepEqual(errors, [2])
    assert.equal(snapshots.length, 0)
    buffer.setOpen(true)
    assert.deepEqual(errors, [2, 0])
    assert.equal(snapshots[0].length, 2000)
    assert.equal(snapshots[0][0].line, '1002')
    for (let i = 0; i < 4201; i++) buffer.push({ line: String(i) })
    assert.equal(snapshots.length, 1)
    flush()
    assert.deepEqual(snapshots[1].map((l) => l.line), Array.from({ length: 2000 }, (_, i) => String(i + 2201)))
    assert.equal(snapshots[0][0].line, '1002')
    buffer.push({ line: 'pending' })
    buffer.clear()
    assert.equal(tick, undefined)
    assert.deepEqual(snapshots.at(-1), [])
    buffer.setOpen(false)
    buffer.push({ line: 'error' })
    buffer.clear()
    assert.equal(tick, undefined)
    assert.equal(errors.at(-1), 0)
    buffer.push({ line: 'failed' })
    flush()
    assert.equal(errors.at(-1), 1)
    buffer.clear()
    buffer.setOpen(true)
    assert.deepEqual(snapshots.at(-1), [])
  } finally {
    delete globalThis.window
  }
})

async function withStats(GetVMStats, run) {
  globalThis.window = { setInterval: () => 1, clearInterval() {} }
  globalThis.document = { hidden: false, addEventListener() {} }
  try {
    const stats = await loadTestModule(`
      export * from './lib/vmStatsPoller'
      export { api } from './wails'
    `)
    stats.api.GetVMStats = GetVMStats
    await run(stats)
  } finally {
    delete globalThis.window
    delete globalThis.document
  }
}

test('concurrent VM subscribers share samples by driver and coalesce invalidations', async () => {
  const requests = []
  const GetVMStats = (driver, vm) => {
    const request = Promise.withResolvers()
    requests.push({ driver, vm, ...request })
    return request.promise
  }
  await withStats(GetVMStats, async ({ subscribeVMStats, refreshVMStats, refreshSubscribedVMStats }) => {
    const seen = []
    const subscribe = (driver, id) => subscribeVMStats(driver, 'guest', true, (s) => seen.push([id, s.value]))
    const off = [subscribe('a', 1), subscribe('a', 2), subscribe('b', 3)]
    assert.deepEqual(requests.map((r) => r.driver), ['a', 'b'])
    requests[0].resolve({ value: 1 })
    requests[1].resolve({ value: 2 })
    await new Promise(setImmediate)
    assert.deepEqual(seen, [[1, 1], [2, 1], [3, 2]])
    off[2]()
    refreshSubscribedVMStats()
    refreshVMStats('a', 'guest', { value: 3 })
    refreshSubscribedVMStats()
    assert.equal(requests.length, 3)
    requests[2].resolve({ value: 4 })
    await new Promise(setImmediate)
    assert.equal(requests.length, 4)
    requests[3].resolve({ value: 5 })
    await new Promise(setImmediate)
    assert.deepEqual(seen.slice(3), [[1, 3], [2, 3], [1, 5], [2, 5]])
    off[0]()
    off[1]()
    refreshSubscribedVMStats()
    assert.equal(requests.length, 4)
  })
})

test('last unsubscribe detaches a stuck sample and late data cannot replace the new entry', async () => {
  const requests = [], seen = []
  await withStats(() => {
    const request = Promise.withResolvers()
    requests.push(request)
    return request.promise
  }, async ({ subscribeVMStats, latestVMStats }) => {
    const subscribe = () => subscribeVMStats('a', 'guest', true, (s) => seen.push(s))
    const old = subscribe()
    old()
    const off = subscribe()
    assert.equal(requests.length, 2)
    requests[1].resolve('new')
    await new Promise(setImmediate)
    requests[0].resolve('stale')
    await new Promise(setImmediate)
    assert.deepEqual(seen, ['new'])
    assert.equal(latestVMStats('a', 'guest'), 'new')
    off()
    assert.equal(latestVMStats('a', 'guest'), null)
  })
})

for (const failure of ['synchronous throw', 'rejected promise']) {
  test(`VM sampling recovers from a ${failure} and still returns cleanup`, async () => {
    let attempts = 0
    const seen = []
    const warn = console.warn
    const warnings = []
    console.warn = (...args) => warnings.push(args)
    try {
      await withStats(() => {
        if (++attempts > 1) return Promise.resolve('ok')
        if (failure === 'synchronous throw') throw Error('offline')
        return Promise.reject(Error('offline'))
      }, async ({ subscribeVMStats, refreshSubscribedVMStats }) => {
        const off = subscribeVMStats('a', 'guest', true, (s) => seen.push(s))
        await new Promise(setImmediate)
        assert.equal(warnings.length, 1)
        refreshSubscribedVMStats()
        await new Promise(setImmediate)
        assert.deepEqual(seen, ['ok'])
        off()
        refreshSubscribedVMStats()
        assert.equal(attempts, 2)
      })
    } finally {
      console.warn = warn
    }
  })
}
