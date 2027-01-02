import assert from 'node:assert/strict'
import path from 'node:path'
import test from 'node:test'
import { createRequire } from 'node:module'

const frontend = path.resolve(import.meta.dirname, '..')
const fromFrontend = createRequire(path.join(frontend, 'package.json'))
const esbuild = createRequire(fromFrontend.resolve('vite/package.json'))('esbuild')

// Replace only the external dependencies so the actual hook can run across renders.
const { outputFiles } = await esbuild.build({
  entryPoints: [path.join(frontend, 'src/components/appSettings/useEndpointConfig.ts')],
  bundle: true,
  write: false,
  format: 'cjs',
  platform: 'node',
  target: 'es2022',
  external: ['react'],
  plugins: [{
    name: 'stub-i18n',
    setup(build) {
      build.onResolve({ filter: /^\.\.\/\.\.\/i18n$/ }, () => ({ path: 'i18n', external: true }))
    },
  }],
})

const tick = () => new Promise((resolve) => setImmediate(resolve))

async function mount(t) {
  const hooks = []
  let cursor = 0
  let pendingEffects = []
  const react = {
    useState(initial) {
      const index = cursor++
      if (!(index in hooks)) {
        const hook = { value: typeof initial === 'function' ? initial() : initial }
        hook.set = (next) => { hook.value = typeof next === 'function' ? next(hook.value) : next }
        hooks[index] = hook
      }
      return [hooks[index].value, hooks[index].set]
    },
    useRef(initial) {
      const index = cursor++
      if (!(index in hooks)) hooks[index] = { current: initial }
      return hooks[index]
    },
    useEffect(effect, deps) {
      const index = cursor++
      const previous = hooks[index]
      if (!previous || deps.some((dep, i) => !Object.is(dep, previous.deps[i]))) {
        const hook = { deps, cleanup: previous?.cleanup }
        hooks[index] = hook
        pendingEffects.push(() => {
          hook.cleanup?.()
          hook.cleanup = effect()
        })
      }
    },
  }
  const module = { exports: {} }
  new Function('require', 'module', 'exports', outputFiles[0].text)((name) => {
    if (name === 'react') return react
    if (name === 'i18n') return { parseAppError: (error) => ({ summary: String(error) }) }
    throw new Error('Unexpected module: ' + name)
  }, module, module.exports)

  const writes = []
  const errors = []
  let refreshes = 0
  const load = async () => null
  const config = {
    initial: { mode: 'a', url: 'https://initial.example' },
    load,
    save: (value) => new Promise((resolve, reject) => { writes.push({ value: { ...value }, resolve, reject }) }),
    test: async () => 'ok',
    normalize: (url) => url.trim(),
    valid: (url) => url.startsWith('https://'),
    isPreset: (url) => url === 'https://preset.example',
    customValue: '__custom__',
    onRefresh: () => { refreshes++ },
    onError: (error) => { errors.push(error) },
  }

  const h = {
    writes,
    errors,
    get refreshes() { return refreshes },
    endpoint: null,
    render() {
      cursor = 0
      h.endpoint = module.exports.useEndpointConfig(config)
      const effects = pendingEffects
      pendingEffects = []
      for (const effect of effects) effect()
      return h.endpoint
    },
    unmount() {
      for (const hook of hooks) {
        if (hook.cleanup) {
          hook.cleanup()
          hook.cleanup = undefined
        }
      }
    },
    async settle(index = writes.length - 1, error) {
      if (error) writes[index].reject(error)
      else writes[index].resolve()
      await tick()
      return h.render()
    },
  }
  t.after(() => h.unmount())
  h.render()
  await tick()
  h.render()
  return h
}

function assertBlocked(h, count) {
  const e = h.render()
  assert.equal(e.saving, true)
  e.commit(true)
  e.changeMode('b')
  e.select('https://preset.example')
  assert.equal(h.writes.length, count, 'save must remain blocked while a write is in flight')
}

for (const fail of [false, true]) {
  test('blur after reverting the draft while a save ' + (fail ? 'fails' : 'succeeds'), async (t) => {
    const h = await mount(t)
    const initial = h.endpoint.draft
    h.endpoint.changeDraft('https://other.example')
    h.render().commit(true)
    h.render().changeDraft(initial)
    const e = await h.settle(0, fail ? new Error('write failed') : undefined)
    assert.equal(e.draft, initial)
    assert.equal(e.feedback, null)
    e.commit(false)
    assert.equal(h.writes.length, fail ? 1 : 2)
    assert.equal(h.refreshes, fail ? 0 : 1)
    if (!fail) {
      assert.equal(h.writes[1].value.url, initial)
      await h.settle()
      h.endpoint.commit(false)
      assert.equal(h.writes.length, 2, 'the restored URL is already saved')
    }
  })

  test('editing a draft during a save releases saving when the write ' + (fail ? 'fails' : 'succeeds'), async (t) => {
    const h = await mount(t)
    h.endpoint.changeDraft('https://first.example')
    h.render().commit(true)
    assert.equal(h.writes.length, 1)
    assert.equal(h.render().saving, true)

    h.endpoint.changeDraft('https://newer.example')
    assertBlocked(h, 1)

    const e = await h.settle(0, fail ? new Error('write failed') : undefined)
    assert.equal(e.saving, false, 'saving must clear after an interrupted save settles')
    assert.equal(e.draft, 'https://newer.example', 'the newer draft must be preserved')
    assert.equal(e.feedback, null)
    assert.deepEqual(h.errors, [])

    e.commit(true)
    assert.equal(h.writes.length, 2)
    assert.deepEqual(h.writes[1].value, { mode: 'a', url: 'https://newer.example' })
    assert.equal(h.render().saving, true)
    await h.settle()
    assert.equal(h.endpoint.saving, false)
    assert.deepEqual(h.endpoint.feedback, { kind: 'saved' })

    h.endpoint.select('https://preset.example')
    assert.equal(h.writes.length, 3)
    assert.equal(h.writes[2].value.url, 'https://preset.example')
    await h.settle()

    h.endpoint.changeMode('b')
    assert.equal(h.writes.length, 4)
    assert.deepEqual(h.writes[3].value, { mode: 'b', url: 'https://preset.example' })
    await h.settle()
    assert.equal(h.endpoint.saving, false)
    assert.equal(h.endpoint.mode, 'b')
  })

  for (const trigger of ['changeMode', 'select']) {
    test(trigger + ' interrupted by a draft edit releases saving after ' + (fail ? 'failure' : 'success'), async (t) => {
      const h = await mount(t)
      if (trigger === 'changeMode') h.endpoint.changeMode('b')
      else h.endpoint.select('https://preset.example')
      assert.equal(h.writes.length, 1)
      h.render().changeDraft('https://edited.example')
      assertBlocked(h, 1)
      await h.settle(0, fail ? new Error('write failed') : undefined)
      assert.equal(h.endpoint.saving, false)
      assert.equal(h.endpoint.draft, 'https://edited.example')
      h.endpoint.commit(true)
      assert.equal(h.writes.length, 2)
      await h.settle()
      assert.equal(h.endpoint.saving, false)
    })
  }
}

test('normal saves sync the saved value and failures report errors and allow retry', async (t) => {
  const h = await mount(t)
  h.endpoint.changeDraft('https://saved.example')
  h.render().commit(false)
  assertBlocked(h, 1)
  const error = new Error('write failed')
  await h.settle(0, error)
  assert.equal(h.endpoint.saving, false)
  assert.deepEqual(h.errors, [error])
  assert.equal(h.refreshes, 0)

  h.endpoint.commit(false)
  assert.equal(h.writes.length, 2)
  await h.settle()
  assert.equal(h.endpoint.saving, false)
  assert.equal(h.endpoint.draft, 'https://saved.example')
  assert.deepEqual(h.endpoint.feedback, { kind: 'saved' })
  assert.equal(h.refreshes, 1)
  h.endpoint.commit(false)
  assert.equal(h.writes.length, 2, 'an unchanged saved URL is not written again on blur')
})

for (const order of [[0, 1], [1, 0]]) {
  test('overlapping saves keep saving until all writes settle: ' + order.join(','), async (t) => {
    const h = await mount(t)
    // Two calls from the same render can start before React commits the saving state.
    const beforeRender = h.endpoint
    beforeRender.select('https://first.example')
    beforeRender.changeMode('b')
    assert.equal(h.writes.length, 2)
    h.render()

    await h.settle(order[0])
    assert.equal(h.endpoint.saving, true, 'the remaining write is still in flight')
    assertBlocked(h, 2)

    await h.settle(order[1])
    assert.equal(h.endpoint.saving, false)
    assert.equal(h.endpoint.mode, 'b', 'an older response must not replace the newer saved mode')
  })
}
