import assert from 'node:assert/strict'
import test from 'node:test'
import { loadTestModule } from './load-test-module.mjs'

const { describeRuntimeStatus, runtimePackages, sameRuntimeId } = await loadTestModule(`export * from './lib/runtimeStatus'`)

const rt = (commit, active = false) => ({
  commit,
  active,
  path: `/runtimes/${commit}`,
  manifest: { qemu_version: 'QEMU 11.1.90' },
})

const remote = (commit) => ({
  commit,
  channel: 'stable',
  archive_size: 100,
})

test('sameRuntimeId matches full and short commits with matching revision suffix', () => {
  assert.equal(sameRuntimeId('6a1f03f', '6a1f03f862b4'), true)
  assert.equal(sameRuntimeId('3731afd-p3', '3731afd-p4'), false)
  assert.equal(sameRuntimeId('3731afd-p3', '3731afd9-p3'), true)
})

test('active runtime matching remote latest is up to date', () => {
  const s = describeRuntimeStatus([rt('6a1f03f', true), rt('2df30ff', false)], remote('6a1f03f'))
  assert.equal(s.activeIsLatest, true)
  assert.equal(s.latestInstalled, true)
  assert.equal(s.updatable, false)
  assert.equal(s.switchRecommended, false)
})

test('a bundled graphics mode tracks updates to its provider', () => {
  const provider = rt('abc1234-p2')
  const mode = { ...rt('abc1234-p2-wire2', true), bundled_with: provider.commit }
  const current = describeRuntimeStatus([provider, mode], remote(provider.commit))
  assert.equal(current.active, mode)
  assert.equal(current.activeIsLatest, true)
  assert.equal(current.switchRecommended, false)
  assert.deepEqual(runtimePackages([mode, provider]), [{ runtime: provider, legacy: mode }])
  assert.equal(describeRuntimeStatus([provider, mode], remote('abc1234-p3')).updatable, true)
})

test('the host shows a bundled mode inside its parent package', async () => {
  globalThis.window = {}
  try {
    const { render } = await loadTestModule(`
      import { createElement } from 'react'
      import { renderToStaticMarkup } from 'react-dom/server.edge'
      import { TooltipProvider } from './ui/controls'
      import { HostView } from './components/HostView'
      export const render = (state) => renderToStaticMarkup(createElement(TooltipProvider, null,
        createElement(HostView, { state, locale: 'en-US' })))
    `)
    const provider = { ...rt('abc1234-p2'), kind: 'reims-vgpu' }
    const mode = { ...rt('abc1234-p2-wire2', true), kind: provider.kind, bundled_with: provider.commit }
    const markup = render({
      host: { os: 'windows', arch: 'amd64', whpx: 'ready', gpus: [], total_ram_gb: 12, free_disk_gb: 100 },
      config: { runtime_channel: 'stable' }, runtimes: [provider, mode], active_runtime: mode,
    })
    assert.equal((markup.match(/Legacy graphics compatibility mode/g) ?? []).length, 1)
    assert.match(markup, /aria-label="Graphics mode"/)
    assert.doesNotMatch(markup, /abc1234-p2-wire2|aria-label="Delete runtime"/)
  } finally {
    delete globalThis.window
  }
})

test('switching to an older runtime while latest is installed flags not-latest instead of up-to-date', () => {
  const s = describeRuntimeStatus([rt('2df30ff', true), rt('6a1f03f', false)], remote('6a1f03f'))
  assert.equal(s.activeIsLatest, false)
  assert.equal(s.latestInstalled, true)
  assert.equal(s.updatable, false)
  assert.equal(s.switchRecommended, true)
})

test('missing remote latest marks runtime as updatable', () => {
  const s = describeRuntimeStatus([rt('2df30ff', true)], remote('6a1f03f'))
  assert.equal(s.activeIsLatest, false)
  assert.equal(s.latestInstalled, false)
  assert.equal(s.updatable, true)
  assert.equal(s.switchRecommended, false)
})

test('Stambha never supplies the online x86 runtime or satisfies its latest commit', () => {
  const arm = { ...rt('6a1f03f'), kind: 'stambha-hosted', manifest: {} }
  const x86 = { ...rt('2df30ff'), kind: 'reims-vgpu' }
  const onlyArm = describeRuntimeStatus([arm], remote(arm.commit))
  assert.equal(onlyArm.active, undefined)
  assert.equal(onlyArm.latestInstalled, false)
  assert.equal(onlyArm.updatable, true)
  const mixed = describeRuntimeStatus([arm, x86], remote(arm.commit))
  assert.equal(mixed.active, x86)
  assert.equal(mixed.latestInstalled, false)
  assert.equal(mixed.updatable, true)
})

test('multiple unselected x86 runtimes require an explicit choice', () => {
  const s = describeRuntimeStatus([rt('first'), rt('second')], remote('first'))
  assert.equal(s.active, undefined)
  assert.equal(s.latestInstalled, true)
})

test('setup and host keep both architecture sections independent before and after import', async () => {
  globalThis.window = {}
  try {
    const { render } = await loadTestModule(`
      import { createElement } from 'react'
      import { renderToStaticMarkup } from 'react-dom/server.edge'
      import { TooltipProvider } from './ui/controls'
      import { Setup } from './components/Setup'
      import { HostView } from './components/HostView'
      export function render(page, state) {
        const view = createElement(page === 'setup' ? Setup : HostView, { locale: 'en-US', state, stage: 'runtime' })
        return renderToStaticMarkup(createElement(TooltipProvider, null, view))
      }
    `)
    const state = {
      host: { os: 'windows', arch: 'amd64', whpx: 'ready', total_ram_gb: 16, avail_ram_gb: 12, free_disk_gb: 100 },
      config: { runtime_channel: 'stable' },
      runtimes: [{ ...rt('arm-preview-revision'), kind: 'stambha-hosted', manifest: { name: 'ARM Preview', runtime_api: '0.1.0' } }],
    }
    const setup = render('setup', state)
    assert.match(setup, /Online install/)
    assert.match(setup, />Done</)
    assert.match(setup, /ARM Preview/)
    assert.doesNotMatch(setup, /Current runtime|>Activate</)
    const host = render('host', state)
    assert.match(host, /Online install/)
    assert.match(host, /ARM Preview/)
    assert.doesNotMatch(host, /Current runtime|>Activate</)
    for (const page of ['setup', 'host']) {
      const empty = render(page, { ...state, runtimes: [] })
      assert.match(empty, /aria-label="x86-64 runtime"/)
      assert.match(empty, /aria-label="ARM64 runtime"/)
      assert.match(empty, /Not installed/)
      assert.match(empty, /Get ARM64 runtime/)
      assert.match(empty, /Import ARM64 package/)
      const arm = { ...rt('stambha-arm64-preview.3'), kind: 'stambha-hosted',
        manifest: { runtime_api: '0.1.0', capabilities: ['stambha.hosted-install'] } }
      const mixed = render(page, { ...state, runtimes: [rt('7165872', true), rt('c3f4008'), arm] })
      const [intel, afterArm] = mixed.split('aria-label="ARM64 runtime"')
      const [stambha, ggSection = ''] = afterArm.split('aria-label="Golden Gate engine')
      assert.match(intel, /7165872/)
      assert.match(intel, /c3f4008/)
      assert.doesNotMatch(intel, /stambha-arm64-preview/)
      assert.match(stambha, /Stambha Preview 3/)
      assert.doesNotMatch(stambha, /Not installed|Incompatible with this client/)
      assert.doesNotMatch(stambha, /Receive alpha builds|>Activate<|Graphics mode|Not installed/)
      if (page === 'host') {
        assert.match(ggSection, /Not installed/)
        const withGG = render(page, { ...state, runtimes: [arm, { ...rt('gg-engine-1'), kind: 'golden-gate', manifest: { name: 'Golden Gate Engine', runtime_api: '0.1.0' } }] })
        const ggInstalled = withGG.split('aria-label="Golden Gate engine')[1] ?? ''
        assert.match(ggInstalled, /Installed/)
        assert.doesNotMatch(ggInstalled, /Not installed/)
      }
    }
  } finally {
    delete globalThis.window
  }
})
