import assert from 'node:assert/strict'
import test from 'node:test'
import { loadTestModule } from './load-test-module.mjs'

const {
  describeFyRunRuntimeStatus,
  describeRuntimeStatus,
  isFyRunPrimaryRuntime,
  resolveFyRunStatus,
  runtimePackages,
  sameRuntimeId,
} = await loadTestModule(`export * from './lib/runtimeStatus'`)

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
      const [intel, stambha] = mixed.split('aria-label="ARM64 runtime"')
      assert.match(intel, /7165872/)
      assert.match(intel, /c3f4008/)
      assert.doesNotMatch(intel, /stambha-arm64-preview/)
      assert.match(stambha, /Stambha Preview 3/)
      assert.doesNotMatch(stambha, /Not installed|Incompatible with this client/)
      assert.doesNotMatch(stambha, /Receive alpha builds|>Activate<|Graphics mode|Not installed/)
    }
  } finally {
    delete globalThis.window
  }
})

test('resolveFyRunStatus hides missing FyRun on non-Windows-x64 hosts and enables fyrunPrimary on Windows x64', () => {
  const missingDoctor = { state: 'not_ready', 'x86-macos-q35': false }
  for (const host of [
    { os: 'linux', arch: 'amd64' },
    { os: 'darwin', arch: 'arm64' },
    { os: 'windows', arch: 'arm64' },
  ]) {
    const info = resolveFyRunStatus([], missingDoctor, host)
    assert.equal(info.reported, false, `${host.os}/${host.arch} must not report missing FyRun`)
    assert.equal(isFyRunPrimaryRuntime([], null, missingDoctor, host), false)
  }

  const winX64 = { os: 'windows', arch: 'amd64' }
  const winInfo = resolveFyRunStatus([], missingDoctor, winX64)
  assert.equal(winInfo.reported, true)
  assert.equal(winInfo.state, 'not_ready')
  assert.equal(isFyRunPrimaryRuntime([], null, missingDoctor, winX64), true)
  assert.equal(isFyRunPrimaryRuntime([rt('6a1f03f', true)], rt('6a1f03f', true), missingDoctor, winX64), true)
})

test('describeFyRunRuntimeStatus tracks install, update, up-to-date, and failed states', () => {
  const winX64 = { os: 'windows', arch: 'amd64' }
  const fy = (commit, caps = ['x86-macos-q35'], active = true) => ({
    kind: 'fyrun',
    commit,
    active,
    dir: `/runtimes/fyrun/${commit}`,
    manifest: { kind: 'fyrun', name: 'FyRun', runtime_api: '1.0.0', capabilities: caps },
  })
  const latest = { kind: 'fyrun', commit: 'fyrun-v1.3.0', channel: 'stable', archive_size: 80_000_000 }

  const fresh = describeFyRunRuntimeStatus([], { state: 'not_ready', 'x86-macos-q35': false }, latest, winX64)
  assert.equal(fresh.active, undefined)
  assert.equal(fresh.updatable, true)
  assert.equal(fresh.activeIsLatest, false)

  const outdated = describeFyRunRuntimeStatus([fy('fyrun-v1.2.0')], { runtime: fy('fyrun-v1.2.0'), state: 'ready', 'x86-macos-q35': true }, latest, winX64)
  assert.equal(outdated.updatable, true)
  assert.equal(outdated.activeIsLatest, false)

  const current = describeFyRunRuntimeStatus([fy('fyrun-v1.3.0')], { runtime: fy('fyrun-v1.3.0'), state: 'ready', 'x86-macos-q35': true }, latest, winX64)
  assert.equal(current.activeIsLatest, true)
  assert.equal(current.updatable, false)

  const switchable = describeFyRunRuntimeStatus(
    [fy('fyrun-v1.2.0', ['x86-macos-q35'], true), fy('fyrun-v1.3.0', ['x86-macos-q35'], false)],
    { runtime: fy('fyrun-v1.2.0'), state: 'ready', 'x86-macos-q35': true },
    latest,
    winX64,
  )
  assert.equal(switchable.switchRecommended, true)
  assert.equal(switchable.updatable, false)

  const failed = describeFyRunRuntimeStatus([fy('fyrun-v1.3.0')], { runtime: fy('fyrun-v1.3.0'), state: 'failed', 'x86-macos-q35': false }, latest, winX64)
  assert.equal(failed.updatable, true)
})

test('RuntimeOnline fyrunPrimary exposes online install, update, cancel, retry/error, and hides missing FyRun on Linux', async () => {
  globalThis.window = {}
  try {
    const { renderView, renderHost, renderSetup } = await loadTestModule(`
      import { createElement } from 'react'
      import { renderToStaticMarkup } from 'react-dom/server.edge'
      import { TooltipProvider } from './ui/controls'
      import { RuntimeOnlineView } from './components/RuntimeOnline'
      import { HostView } from './components/HostView'
      import { Setup } from './components/Setup'
      const wrap = (node) => renderToStaticMarkup(createElement(TooltipProvider, null, node))
      export const renderView = (props) => wrap(createElement(RuntimeOnlineView, props))
      export const renderHost = (state) => wrap(createElement(HostView, { locale: 'en-US', state }))
      export const renderSetup = (state) => wrap(createElement(Setup, { locale: 'en-US', state, stage: 'runtime' }))
    `)
    const winX64 = { os: 'windows', arch: 'amd64' }
    const noop = () => {}
    const fy = (commit, caps = ['x86-macos-q35']) => ({
      kind: 'fyrun',
      commit,
      active: true,
      dir: `D:/Data/runtimes/fyrun/${commit}`,
      manifest: { kind: 'fyrun', name: 'FyRun', runtime_api: '1.0.0', capabilities: caps },
    })
    const base = {
      locale: 'en-US',
      channel: 'stable',
      installed: [],
      host: winX64,
      fyrun: { state: 'not_ready', 'x86-macos-q35': false },
      fyrunPrimary: true,
      task: null,
      remote: null,
      error: '',
      onRetry: noop,
      onChannel: noop,
      onInstall: noop,
      onActivate: async () => {},
      onCancel: noop,
    }

    // 1. Fresh install loading state shows ellipsis and alpha channel toggle.
    const loadingHtml = renderView(base)
    assert.match(loadingHtml, /FyRun runtime/)
    assert.match(loadingHtml, /Not installed/)
    assert.match(loadingHtml, />…</)
    assert.match(loadingHtml, /Receive alpha builds/)

    // 2. Fresh install with remote FyRun release renders primary Install button.
    const installHtml = renderView({
      ...base,
      remote: [{ kind: 'fyrun', commit: 'fyrun-v1.3.0', channel: 'stable', archive_size: 80_000_000 }],
    })
    assert.match(installHtml, /fyrun-v1\.3\.0/)
    assert.match(installHtml, />Install</)

    // 3. Existing FyRun with newer release renders Update button.
    const oldPkg = fy('fyrun-v1.2.0')
    const updateHtml = renderView({
      ...base,
      installed: [oldPkg],
      fyrun: { runtime: oldPkg, state: 'ready', 'x86-macos-q35': true },
      remote: [{ kind: 'fyrun', commit: 'fyrun-v1.3.0', channel: 'stable', archive_size: 80_000_000 }],
    })
    assert.match(updateHtml, /fyrun-v1\.2\.0/)
    assert.match(updateHtml, /fyrun-v1\.3\.0/)
    assert.match(updateHtml, />Update</)

    // 4. Up-to-date FyRun shows Up to date badge and no Install/Update button.
    const latestPkg = fy('fyrun-v1.3.0')
    const upToDateHtml = renderView({
      ...base,
      installed: [latestPkg],
      fyrun: { runtime: latestPkg, state: 'ready', 'x86-macos-q35': true },
      remote: [{ kind: 'fyrun', commit: 'fyrun-v1.3.0', channel: 'stable', archive_size: 80_000_000 }],
    })
    assert.match(upToDateHtml, /Up to date/)
    assert.doesNotMatch(upToDateHtml, />Install<|>Update</)

    // 5. Running download renders progress and cancelable pause control.
    const runningHtml = renderView({
      ...base,
      task: { id: 'rt-1', kind: 'runtime-install', status: 'running', cancelable: true, step: 'Downloading runtime fyrun-v1.3.0', done: 42_000_000, total: 100_000_000, percent: 42 },
    })
    assert.match(runningHtml, /42%/)
    assert.match(runningHtml, /task-inline/)
    assert.match(runningHtml, /Pause download/)

    // 6. Remote lookup failure renders error message and Retry button.
    const errorHtml = renderView({ ...base, error: 'HTTP 403 rate limit exceeded' })
    assert.match(errorHtml, /GitHub API rate limit reached/)
    assert.match(errorHtml, />Retry</)

    // 7. Setup on fresh Windows x64 renders FyRun online loading + alpha switch + import button.
    const setupHtml = renderSetup({
      host: { os: 'windows', arch: 'amd64', whpx: 'ready', total_ram_gb: 16, avail_ram_gb: 12, free_disk_gb: 100 },
      config: { runtime_channel: 'stable' },
      runtimes: [],
      fyrun: { state: 'not_ready', 'x86-macos-q35': false },
    })
    assert.match(setupHtml, /FyRun runtime/)
    assert.match(setupHtml, /Receive alpha builds/)
    assert.match(setupHtml, /Import a local package/)

    // 8. Linux x64 host with backend default {state:'not_ready'} must NOT render FyRun missing row.
    const linuxHostHtml = renderHost({
      host: { os: 'linux', arch: 'amd64', kvm: 'ready', gpus: [], total_ram_gb: 16, avail_ram_gb: 12, free_disk_gb: 100 },
      config: { runtime_channel: 'stable' },
      runtimes: [],
      fyrun: { state: 'not_ready', 'x86-macos-q35': false },
    })
    assert.doesNotMatch(linuxHostHtml, /FyRun runtime/)
  } finally {
    delete globalThis.window
  }
})
